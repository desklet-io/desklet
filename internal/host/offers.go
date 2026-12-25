package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/desklet-io/desklet/internal/acp"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
)

const offerBound = 2 * time.Minute

func (c *connector) wakeOffers() {
	select {
	case c.offerWake <- struct{}{}:
	default:
	}
}

func (c *connector) offerLoop(ctx context.Context) error {
	for {
		refreshed, retryAt := c.refreshOffers(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if refreshed {
			if err := c.retry(ctx, "report the state", c.report); err != nil {
				return err
			}
		}

		retry := time.NewTimer(time.Until(retryAt))
		if retryAt.IsZero() {
			retry.Stop()
		}
		select {
		case <-ctx.Done():
			retry.Stop()
			return ctx.Err()
		case <-c.offerWake:
		case <-retry.C:
		}
		retry.Stop()
	}
}

func (c *connector) refreshOffers(ctx context.Context) (refreshed bool, retryAt time.Time) {
	cfg, err := c.dir.LoadConfig()
	if err != nil {
		c.log.Warn("could not read the config", "err", err)
		return false, time.Time{}
	}

	c.mu.Lock()
	eval, detected := c.eval, c.runtimes
	c.mu.Unlock()
	if eval == nil {
		return false, time.Time{}
	}

	for _, d := range detected {
		for _, way := range offerWays(d, *eval, cfg) {
			protection := wayProtection(d, *eval, way)
			fp := d.Fingerprint(way, c.version, protection)
			offer, err := runtimes.LoadOffer(c.dir, d.Spec.ID, way)
			if err != nil {
				c.log.Warn("could not read the program's models", "runtime", d.Spec.ID, "way", way, "err", err)
			}
			if !offer.Due(fp, time.Now()) {
				retryAt = failedRetry(retryAt, offer)
				continue
			}

			offer = readOffer(ctx, c.sup.run, d, protection != protectionNone, way, offerBound)
			if ctx.Err() != nil {
				return refreshed, retryAt
			}
			offer.Fingerprint = fp
			if err := runtimes.SaveOffer(c.dir, d.Spec.ID, way, offer); err != nil {
				c.log.Warn("could not save the program's models", "runtime", d.Spec.ID, "way", way, "err", err)
				continue
			}
			refreshed = true
			retryAt = failedRetry(retryAt, offer)
		}
	}
	return refreshed, retryAt
}

func failedRetry(at time.Time, o runtimes.Offer) time.Time {
	if !o.Failed {
		return at
	}
	next := o.At.Add(runtimes.OfferRetry)
	if at.IsZero() || next.Before(at) {
		return next
	}
	return at
}

func offerWays(d runtimes.Detected, eval Evaluation, cfg hoststate.Config) []runtimes.Payment {
	if !d.Runnable() {
		return nil
	}
	if !eval.Protects(d.Spec) {
		if d.SignedIn && (cfg.UnprotectedAllowedAt != nil || cfg.FullAccessAllowedAt != nil) {
			return []runtimes.Payment{""}
		}
		return nil
	}

	var ways []runtimes.Payment
	for _, w := range d.Ways() {
		if w.Ready {
			ways = append(ways, w.Payment)
		}
	}
	if d.SignedIn && cfg.FullAccessAllowedAt != nil {
		ways = append(ways, runtimes.OfferFullAccess)
	}
	return ways
}

func wayProtection(d runtimes.Detected, eval Evaluation, way runtimes.Payment) string {
	if way == runtimes.OfferFullAccess {
		return protectionNone
	}
	return eval.RuntimeProtection(d.Spec)
}

func readOffer(ctx context.Context, opts runOpts, rt runtimes.Detected, protected bool, way runtimes.Payment,
	bound time.Duration) runtimes.Offer {
	r, err := newOfferRunner(opts, rt, protected, way)
	if err == nil {
		var offer runtimes.Offer
		offer, err = r.readModels(ctx, bound)
		if err == nil && way == runtimes.PaymentChatGPT {
			offer, err = channelOffer(ctx, rt, offer)
		}
		if err == nil {
			offer.At = time.Now().UTC()
			return offer
		}
	}

	opts.Log.Info("could not read the program's models", "runtime", rt.Spec.ID, "way", way, "err", logErr(err))
	return runtimes.Offer{Failed: true, At: time.Now().UTC()}
}

func channelOffer(ctx context.Context, rt runtimes.Detected, offer runtimes.Offer) (runtimes.Offer, error) {
	if rt.ChatGPT == nil {
		return runtimes.Offer{}, errors.New("no ChatGPT sign-in")
	}
	return rt.ChatGPT.ChannelOffer(ctx, rt.Version, offer)
}

func newOfferRunner(opts runOpts, rt runtimes.Detected, protected bool, way runtimes.Payment) (*runner, error) {
	run := "offer:" + runtimes.OfferID(rt.Spec.ID, way)
	tmp, err := opts.Dir.OfferTemp(runtimes.OfferID(rt.Spec.ID, way))
	if err != nil {
		return nil, err
	}

	cwd := filepath.Join(tmp, "work")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		return nil, fmt.Errorf("make the offer folder: %w", err)
	}

	r := newRunner(opts, hostapi.Start{Run: run}, runFolder{Path: cwd, Label: run}, rt, hoststate.Run{Run: run, Cwd: cwd})
	r.protected, r.way, r.isOffer = protected, way, true
	return r, nil
}

func (r *runner) readModels(ctx context.Context, bound time.Duration) (runtimes.Offer, error) {
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	defer r.cleanup()
	defer r.agentCancel()
	unlink := context.AfterFunc(ctx, r.agentCancel)
	defer unlink()

	if _, err := r.spawn(ctx, r.folder.Path); err != nil {
		return runtimes.Offer{}, err
	}
	defer r.closeAndShutdown(ctx)

	if err := r.initialize(ctx); err != nil {
		return runtimes.Offer{}, err
	}
	sess, err := r.conn.NewSession(ctx, r.folder.Path, nil)
	if err != nil {
		return runtimes.Offer{}, err
	}
	r.setSession(sess.SessionID)

	return r.offered(ctx, sess.ConfigOptions)
}

func (r *runner) offered(ctx context.Context, options []acp.ConfigOption) (runtimes.Offer, error) {
	offer := runtimes.Offer{Models: []runtimes.Model{}, DefaultEfforts: choices(options, acp.CategoryThoughtLevel)}
	i := slices.IndexFunc(options, func(o acp.ConfigOption) bool { return o.Category == acp.CategoryModel })
	if i < 0 {
		return offer, nil
	}
	offer.DefaultModel, _ = currentName(options, acp.CategoryModel)

	model := options[i]
	for _, v := range model.Options {
		if v.Value == noChoice {
			continue
		}
		got, err := r.conn.SetConfigOption(ctx, r.sessionID, model.ID, v.Value)
		if ctx.Err() != nil {
			return runtimes.Offer{}, ctx.Err()
		}
		if err != nil {
			r.log.Info("could not read a model's levels", "model", v.Value, "err", logErr(err))
			continue
		}
		offer.Models = append(offer.Models, runtimes.Model{
			Value: v.Value, Name: cmp.Or(v.Name, v.Value), Efforts: choices(got, acp.CategoryThoughtLevel),
		})
	}
	if len(offer.Models) == 0 && slices.ContainsFunc(model.Options, func(v acp.ConfigValue) bool { return v.Value != noChoice }) {
		return runtimes.Offer{}, errors.New("could not read any model")
	}
	return offer, nil
}

func choices(options []acp.ConfigOption, category string) []runtimes.Choice {
	out := []runtimes.Choice{}
	i := slices.IndexFunc(options, func(o acp.ConfigOption) bool { return o.Category == category })
	if i < 0 {
		return out
	}
	for _, v := range options[i].Options {
		if v.Value != noChoice {
			out = append(out, runtimes.Choice{Value: v.Value, Name: cmp.Or(v.Name, v.Value)})
		}
	}
	return out
}
