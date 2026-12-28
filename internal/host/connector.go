package host

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/display"
	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
)

const protectionNone = "none"

const (
	reasonUnknownKind = "this version of desklet does not know the command"
	reasonUnreadable  = "the command could not be read"
	reasonCrashed     = "the command failed on the computer"
	reasonNotRunning  = "the run is not active on the computer"
	reasonOwnerOnly   = "the run started without protection, so only the owner reaches it"
	reasonAnswersFull = "too many answers are waiting"
)

const (
	maxReportModels  = 20
	maxReportEfforts = 8
	maxChoiceValue   = 64
	maxChoiceName    = 48
)

var errDisconnected = errors.New("the computer was disconnected from Desklet")

type connectorAPI interface {
	runAPI
	PutState(ctx context.Context, s hostapi.State) (hostapi.StateResult, error)
	Sync(ctx context.Context, cursor int64, wait time.Duration) (hostapi.SyncResult, error)
	Ack(ctx context.Context, acks []hostapi.Ack) error
}

type connector struct {
	api     connectorAPI
	sup     *Supervisor
	dir     *hoststate.Dir
	log     *slog.Logger
	version string
	maxRuns int
	home    string
	osVer   string
	wait    time.Duration
	minPoll time.Duration
	backoff time.Duration
	status  func(func(*hoststate.Status))
	protect Evaluator

	offerWake  chan struct{}
	branchWake chan struct{}

	reportMu sync.Mutex
	mu       sync.Mutex
	eval     *Evaluation
	evalGen  int
	runtimes []runtimes.Detected
	revision int
	staleGen int
	reported []hostapi.Runtime
	folders  []string
	branches map[string]*hostapi.Branches
	git      *hostapi.GitState
	gh       string

	reportedFullAccess bool

	server       hostapi.Server
	serverLogged bool
}

func (c *connector) setRuntimes(rts []runtimes.Detected) (changed bool) {
	c.mu.Lock()
	var eval Evaluation
	if c.eval != nil {
		eval = *c.eval
	}
	changed = !slices.EqualFunc(runtimeReport(rts, eval, c.reportedFullAccess), c.reported, func(a, b hostapi.Runtime) bool {
		return reflect.DeepEqual(a, b)
	})
	if changed {
		c.eval = nil
		c.evalGen++
	}
	c.runtimes = rts
	c.mu.Unlock()

	c.sup.SetRuntimes(rts)
	c.wakeOffers()
	return changed
}

func (c *connector) dropUnavailable() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.eval == nil || c.eval.State != hoststate.ProtectionUnavailable {
		return false
	}
	c.eval = nil
	c.evalGen++
	return true
}

func (c *connector) reportedRevision() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.revision
}

func (c *connector) markStale() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.revision = -1
	c.staleGen++
}

func (c *connector) report(ctx context.Context) error {
	c.reportMu.Lock()
	defer c.reportMu.Unlock()

	cfg, err := c.dir.LoadConfig()
	if err != nil {
		return err
	}
	cfg.Folders = presentFolders(cfg.Folders)

	c.mu.Lock()
	cached, gen, staleGen := c.eval, c.evalGen, c.staleGen
	c.mu.Unlock()
	if cached == nil || !cached.evaluatedFor(cfg.Protection) {
		e := c.protect.Evaluate(ctx)
		cached = &e
		c.log.Info("checked protection", "state", e.State, "mechanism", e.Mechanism, "reason", e.Reason)
	}
	eval := *cached

	c.mu.Lock()
	if c.evalGen == gen {
		c.eval = cached
	}
	detected := c.runtimes
	c.mu.Unlock()
	c.sup.SetProtection(eval)

	fullAccess := cfg.FullAccessAllowedAt != nil
	rts := runtimeReport(detected, eval, fullAccess)
	offers := matchingOffers(c.dir, c.log, detected, eval, c.version)
	branches := folderBranches(ctx, c.sup.opts.Git, cfg.Folders, c.log)
	st := buildState(cfg, rts, offers, eval, c.home, c.osVer, c.version, c.maxRuns, branches)
	st.Git, st.GH = gitTools(ctx, c.sup.opts.Git, c.sup.opts.Forge)

	byPath := make(map[string]hoststate.Folder, len(cfg.Folders))
	for _, f := range cfg.Folders {
		byPath[display.ReportPath(c.home, f.Path)] = f
	}

	res, err := c.api.PutState(ctx, st)
	if err != nil {
		return err
	}

	byID := make(map[string]hoststate.Folder, len(res.Folders))
	for _, f := range res.Folders {
		if cf, ok := byPath[f.Path]; ok {
			byID[f.ID] = cf
		}
	}
	c.sup.SetReport(res.Host.ID, res.Host.Name, byID)
	c.setServer(res.Server)

	if _, err := c.sup.sync.update(func(s *hoststate.Sync) {
		if s.HostID != res.Host.ID {
			*s = hoststate.Sync{HostID: res.Host.ID}
		}
	}); err != nil {
		return err
	}

	c.mu.Lock()
	if c.staleGen == staleGen {
		c.revision = cfg.Revision
	}
	c.reported, c.folders, c.branches, c.git, c.gh = rts, folderPaths(cfg.Folders), branches, st.Git, st.GH
	c.reportedFullAccess = fullAccess
	c.mu.Unlock()
	c.status(func(s *hoststate.Status) {
		s.Host = &hoststate.StatusHost{ID: res.Host.ID, Name: res.Host.Name}
		s.ReportedRevision = cfg.Revision
		s.Protection = eval.Status(detected)
		s.UpdateRequired = nil
	})
	c.log.Info("reported the state to Desklet", "host", res.Host.ID, "revision", cfg.Revision,
		"folders", len(st.Folders), "runtimes", len(rts))
	c.wakeOffers()
	return nil
}

func (c *connector) setServer(s hostapi.Server) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.server = s
	if c.serverLogged {
		return
	}

	missing := slices.DeleteFunc(slices.Clone(hostapi.ServerFeatures), func(f string) bool {
		return slices.Contains(s.Features, f)
	})
	if s.Protocol == hostapi.Protocol && len(missing) == 0 {
		return
	}
	c.serverLogged = true
	c.log.Warn("Desklet is on a different version; what it lacks stays off", "server", s.Version,
		"protocol", s.Protocol, "want_protocol", hostapi.Protocol, "missing", missing)
}

func (c *connector) serverHas(feature string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Contains(c.server.Features, feature)
}

func (c *connector) syncLoop(ctx context.Context) error {
	b := backoff{base: c.backoff}
	for {
		s, err := c.sup.sync.load()
		if err != nil {
			return err
		}
		c.ack(ctx, s.PendingAcks)

		sent := s.Cursor
		polled := time.Now()
		res, err := c.api.Sync(ctx, s.Cursor, c.wait)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if isDisconnect(err) {
				return errDisconnected
			}
			if mustStop(err) {
				return err
			}

			wait := b.next(err)
			c.log.Warn("could not reach Desklet", "err", err, "retry", wait)
			c.status(func(s *hoststate.Status) { s.LastError = err.Error() })
			if !sleep(ctx, wait) {
				return ctx.Err()
			}
			continue
		}
		b.reset()

		acks := make([]hostapi.Ack, 0, len(res.Commands))
		for _, cmd := range res.Commands {
			acks = append(acks, c.dispatch(ctx, cmd))
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}

		useHead := c.serverHas(hostapi.ServerFeatureHead)
		s, err = c.sup.sync.update(func(s *hoststate.Sync) { advanceCursor(s, sent, res, acks, useHead) })
		if err != nil {
			return err
		}

		now := time.Now().UTC()
		c.status(func(st *hoststate.Status) { st.LastSyncAt, st.LastError = &now, "" })
		c.ack(ctx, s.PendingAcks)

		if !sleep(ctx, c.minPoll-time.Since(polled)) {
			return ctx.Err()
		}
	}
}

// a head below the cursor the host sent means Desklet's database was restored and reuses seqs, so start over
func advanceCursor(s *hoststate.Sync, sent int64, res hostapi.SyncResult, acks []hostapi.Ack, useHead bool) {
	if !useHead || res.Head >= sent {
		s.PendingAcks = append(s.PendingAcks, acks...)
		s.Cursor = max(s.Cursor, res.Cursor)
		return
	}

	s.Cursor, s.PendingAcks = 0, nil
}

func (c *connector) ack(ctx context.Context, acks []hostapi.Ack) {
	for chunk := range slices.Chunk(acks, hostapi.MaxAcks) {
		err := c.api.Ack(ctx, chunk)
		switch {
		case errors.Is(err, hostapi.ErrRejected):
			c.log.Warn("Desklet refused to confirm commands; dropping them", "commands", len(chunk), "err", err)
		case err != nil:
			c.log.Warn("could not confirm commands, retrying on the next sync", "commands", len(acks), "err", err)
			return
		}

		if _, err := c.sup.sync.update(func(s *hoststate.Sync) {
			s.PendingAcks = slices.DeleteFunc(s.PendingAcks, func(q hostapi.Ack) bool {
				return slices.ContainsFunc(chunk, func(a hostapi.Ack) bool { return a.Seq == q.Seq })
			})
		}); err != nil {
			c.log.Warn("could not save the confirmed commands", "err", err)
		}
	}
}

// a command that crashes is logged and acked like any other, so it is never delivered again
func (c *connector) dispatch(ctx context.Context, cmd hostapi.Command) hostapi.Ack {
	ack := hostapi.Ack{Seq: cmd.Seq, Result: hostapi.AckDropped, Reason: reasonCrashed}
	guarded(c.log.With("seq", cmd.Seq, "kind", cmd.Kind), "a command", func() {
		ack.Result, ack.Reason = c.handle(ctx, cmd)
	})()
	return ack
}

func (c *connector) handle(ctx context.Context, cmd hostapi.Command) (result, reason string) {
	v, err := cmd.Decode()
	if errors.Is(err, hostapi.ErrUnknownKind) {
		c.log.Warn("skipped a command this version does not know", "seq", cmd.Seq, "kind", cmd.Kind)
		return hostapi.AckUnsupported, reasonUnknownKind
	}
	if err != nil {
		c.log.Warn("skipped a command", "seq", cmd.Seq, "kind", cmd.Kind, "err", err)
		return hostapi.AckDropped, reasonUnreadable
	}

	switch v := v.(type) {
	case *hostapi.Start:
		c.sup.Start(ctx, cmd.Seq, *v)
	case *hostapi.Cancel:
		c.sup.Cancel(v.Run)
	case *hostapi.Message:
		return c.sup.Message(*v)
	case *hostapi.Answer:
		return c.sup.Answer(*v)
	case *hostapi.Ask:
		c.sup.Ask(ctx, cmd.Seq, *v)
	case *hostapi.CopyCommand:
		c.sup.Copy(*v)
	case *hostapi.DeliverCommand:
		c.sup.Deliver(*v)
	case *hostapi.DeleteBranchCommand:
		c.sup.DeleteBranch(*v)
	case *hostapi.RemoveCommand:
		c.sup.RemoveFolder(ctx, v.Folder)
	default:
		c.log.Warn("skipped a command", "seq", cmd.Seq, "kind", cmd.Kind)
		return hostapi.AckUnsupported, reasonUnknownKind
	}
	return hostapi.AckApplied, ""
}

func (c *connector) retry(ctx context.Context, what string, fn func(context.Context) error) error {
	b := backoff{base: c.backoff}
	for {
		err := fn(ctx)
		switch {
		case err == nil:
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		case isDisconnect(err):
			return errDisconnected
		case mustStop(err):
			return err
		}

		wait := b.next(err)
		c.log.Warn("could not "+what, "err", err, "retry", wait)
		c.status(func(s *hoststate.Status) { s.LastError = err.Error() })
		if !sleep(ctx, wait) {
			return ctx.Err()
		}
	}
}

func buildState(cfg hoststate.Config, rts []hostapi.Runtime, offers map[string]runtimes.Offer, eval Evaluation,
	home, osVer, version string, maxRuns int, branches map[string]*hostapi.Branches) hostapi.State {
	st := hostapi.State{
		Name: cfg.Name, Platform: platformName(), OSVersion: osVer, AppVersion: version,
		Protection: eval.mechanism(), Network: cfg.Protection.NetworkRule(),
		Features: []string{hostapi.FeatureCopy, hostapi.FeatureRemove, hostapi.FeatureStopAsking, hostapi.FeatureAuthors,
			hostapi.FeatureDeliver, hostapi.FeatureAgentAccess},
		MaxRuns: maxRuns, Runtimes: make([]hostapi.Runtime, 0, len(rts)),
		Folders: make([]hostapi.Folder, 0, len(cfg.Folders)),
	}
	if st.Name == "" {
		st.Name = DefaultName()
	}

	for _, rt := range rts {
		st.Runtimes = append(st.Runtimes, withOffers(rt, offers))
	}

	for _, f := range cfg.Folders {
		st.Folders = append(st.Folders, hostapi.Folder{
			Path: display.ReportPath(home, f.Path), Label: f.Label, Git: f.Git, Worktrees: f.Copies(), Own: f.Own,
			Deliver: f.DeliverLimit(), Branches: branches[f.Path],
		})
	}
	return st
}

// the top-level models are the default way's, the first ready one
func withOffers(rt hostapi.Runtime, offers map[string]runtimes.Offer) hostapi.Runtime {
	if rt.FullAccess != nil {
		rt.FullAccess = fullAccessOffer(*rt.FullAccess, rt.ID, offers)
	}
	if len(rt.Payments) == 0 {
		if o, ok := offers[rt.ID]; ok {
			rt.Models, rt.DefaultEfforts, rt.DefaultModel = offerModels(o)
		}
		return rt
	}

	rt.Payments = slices.Clone(rt.Payments)
	top := -1
	for i, p := range rt.Payments {
		o, ok := offers[runtimes.OfferID(rt.ID, runtimes.Payment(p.Kind))]
		switch {
		case !p.Ready:
			p.Models, p.DefaultEfforts = []hostapi.Model{}, []hostapi.Choice{}
		case ok:
			p.Models, p.DefaultEfforts, p.DefaultModel = offerModels(o)
		}
		rt.Payments[i] = p
		if top < 0 && p.Ready {
			top = i
		}
	}
	if top >= 0 {
		p := rt.Payments[top]
		rt.Models, rt.DefaultEfforts, rt.DefaultModel = p.Models, p.DefaultEfforts, p.DefaultModel
	}
	return rt
}

func fullAccessOffer(fa hostapi.FullAccess, id string, offers map[string]runtimes.Offer) *hostapi.FullAccess {
	o, ok := offers[runtimes.OfferID(id, runtimes.OfferFullAccess)]
	switch {
	case !fa.Allowed || !fa.SignedIn:
		fa.Models, fa.DefaultEfforts = []hostapi.Model{}, []hostapi.Choice{}
	case ok:
		fa.Models, fa.DefaultEfforts, fa.DefaultModel = offerModels(o)
	}
	return &fa
}

func offerModels(o runtimes.Offer) (models []hostapi.Model, efforts []hostapi.Choice, defaultModel string) {
	if reportable(o.DefaultModel, o.DefaultModel) {
		defaultModel = o.DefaultModel
	}
	return reportModels(o.Models), reportChoices(o.DefaultEfforts), defaultModel
}

func runtimeReport(rts []runtimes.Detected, eval Evaluation, fullAccess bool) []hostapi.Runtime {
	out := []hostapi.Runtime{}
	for _, d := range rts {
		r, ok := d.Report(eval.Protects(d.Spec))
		if !ok {
			continue
		}

		rt := hostapi.Runtime{
			ID: r.ID, Name: r.Name, Version: r.Version, SignedIn: r.SignedIn, Protection: eval.RuntimeProtection(d.Spec),
		}
		for _, w := range r.Ways {
			rt.Payments = append(rt.Payments, hostapi.Payment{Kind: string(w.Payment), Ready: w.Ready})
		}
		if eval.Protects(d.Spec) {
			rt.FullAccess = &hostapi.FullAccess{Allowed: fullAccess, SignedIn: d.SignedIn}
		}
		out = append(out, rt)
	}
	return out
}

func matchingOffers(dir *hoststate.Dir, log *slog.Logger, rts []runtimes.Detected, eval Evaluation,
	version string) map[string]runtimes.Offer {
	out := map[string]runtimes.Offer{}
	for _, d := range rts {
		for _, way := range reportWays(d, eval.Protects(d.Spec)) {
			o, err := runtimes.LoadOffer(dir, d.Spec.ID, way)
			if err != nil {
				log.Warn("could not read the program's models", "runtime", d.Spec.ID, "way", way, "err", err)
				continue
			}
			if !o.Failed && o.Fingerprint == d.Fingerprint(way, version, wayProtection(d, eval, way)) {
				out[runtimes.OfferID(d.Spec.ID, way)] = o
			}
		}
	}
	return out
}

func reportWays(d runtimes.Detected, protected bool) []runtimes.Payment {
	if !protected {
		return []runtimes.Payment{""}
	}
	var ways []runtimes.Payment
	for _, w := range d.Ways() {
		ways = append(ways, w.Payment)
	}
	return append(ways, runtimes.OfferFullAccess)
}

func reportModels(models []runtimes.Model) []hostapi.Model {
	out := []hostapi.Model{}
	seen := map[string]bool{}
	for _, m := range models {
		if len(out) == maxReportModels || seen[m.Value] || !reportable(m.Value, m.Name) {
			continue
		}
		seen[m.Value] = true
		out = append(out, hostapi.Model{Value: m.Value, Name: m.Name, Efforts: reportChoices(m.Efforts)})
	}
	return out
}

func reportChoices(list []runtimes.Choice) []hostapi.Choice {
	out := []hostapi.Choice{}
	seen := map[string]bool{}
	for _, c := range list {
		if len(out) == maxReportEfforts || seen[c.Value] || !reportable(c.Value, c.Name) {
			continue
		}
		seen[c.Value] = true
		out = append(out, hostapi.Choice{Value: c.Value, Name: c.Name})
	}
	return out
}

func reportable(value, name string) bool {
	v, n := utf8.RuneCountInString(value), utf8.RuneCountInString(name)
	return v >= 1 && v <= maxChoiceValue && n >= 1 && n <= maxChoiceName &&
		utf8.ValidString(value) && utf8.ValidString(name) &&
		!strings.ContainsFunc(value, unicode.IsControl) && !strings.ContainsFunc(name, unicode.IsControl)
}

func homeText(home, text string) string {
	if home == "" {
		return text
	}
	for _, h := range []string{folders.ResolveLoose(home), home} {
		text = strings.ReplaceAll(text, filepath.Clean(h)+string(filepath.Separator), "~"+string(filepath.Separator))
	}
	return text
}

func isDisconnect(err error) bool {
	return errors.Is(err, hostapi.ErrUnauthorized) || errors.Is(err, credentials.ErrLoginRequired)
}

func isUpdateRequired(err error) bool {
	var e *hostapi.UpdateRequiredError
	return errors.As(err, &e)
}

func mustStop(err error) bool {
	return isUpdateRequired(err) || errors.Is(err, hostapi.ErrReplaced)
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func fileTime(path string) time.Time {
	fi, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}
