package host

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/forge"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
)

const (
	defaultPRPoll    = 2 * time.Minute
	prWatchFor       = 14 * 24 * time.Hour
	maxPRComments    = 20
	maxPRCommentBody = 2000
	maxPRChecks      = 20
	maxPRCheckName   = 200
	maxPRAuthor      = 64

	prOpen = "open"
)

var (
	actionsRun     = regexp.MustCompile(`/actions/runs/(\d+)`)
	failedOutcomes = []string{"FAILURE", "TIMED_OUT", "ACTION_REQUIRED", "STARTUP_FAILURE", "ERROR"}
)

type prReader interface {
	View(ctx context.Context, remote string, number int) (*forge.PRView, error)
	FailedLog(ctx context.Context, remote string, run int64) (string, error)
}

type prPoster interface {
	PullRequest(ctx context.Context, delivery string, req hostapi.PRReport) error
}

// prWatch reads the pull requests deliveries opened with read-only gh calls and tells Desklet what changed
type prWatch struct {
	dir   *hoststate.Dir
	forge prReader
	api   prPoster
	log   *slog.Logger
	now   func() time.Time
}

func (h *Host) watchPRs(ctx context.Context, c *connector, api prPoster) error {
	w := &prWatch{dir: h.opts.Dir, forge: h.opts.Forge, api: api, log: h.log, now: time.Now}
	for {
		jitter := time.Duration(rand.Int64N(int64(h.opts.PRPoll)/4 + 1)) //nolint:gosec // spreading polls needs no crypto
		if !sleep(ctx, h.opts.PRPoll+jitter) {
			return ctx.Err()
		}
		if c.serverHas(hostapi.ServerFeaturePRs) {
			w.check(ctx)
		}
	}
}

func (w *prWatch) check(ctx context.Context) {
	list, err := w.dir.PRs()
	if err != nil {
		w.log.Warn("could not read the pull requests", "err", err)
	}
	for _, p := range list {
		if ctx.Err() != nil {
			return
		}
		w.checkOne(ctx, p)
	}
}

func (w *prWatch) checkOne(ctx context.Context, p hoststate.PullRequest) {
	log := w.log.With("delivery", p.Delivery, "pr", p.Number)
	if w.now().Sub(p.OpenedAt) > prWatchFor {
		log.Info("stopped watching a pull request after 14 days")
		w.drop(p, log)
		return
	}

	v, err := w.forge.View(ctx, p.Remote, p.Number)
	if err != nil {
		log.Warn("could not read the pull request", "err", err)
		return
	}

	rep, seen := prReport(v, p.Seen)
	key := reportKey(rep)
	ended := rep.State != prOpen
	if key == p.Reported && len(rep.Comments) == 0 {
		if ended {
			w.drop(p, log)
		}
		return
	}

	if rep.Checks.State == "failure" && key != p.Reported {
		rep.Log = w.failedLog(ctx, p.Remote, v.Checks, log)
	}
	rep = fitPRReport(rep)

	err = w.api.PullRequest(ctx, p.Delivery, rep)
	switch {
	case errors.Is(err, hostapi.ErrNotWaiting), errors.Is(err, hostapi.ErrRejected):
		log.Info("Desklet no longer follows the pull request")
		w.drop(p, log)
		return
	case err != nil:
		log.Warn("could not report the pull request, trying again later", "err", err)
		return
	}

	log.Info("reported a pull request change", "state", rep.State, "checks", rep.Checks.State, "review", rep.Review)
	if ended {
		w.drop(p, log)
		return
	}
	p.Reported, p.Seen = key, seen
	if err := w.dir.SavePR(p); err != nil {
		log.Warn("could not save the pull request", "err", err)
	}
}

// Desklet refuses a NUL or an oversized body, and a refusal ends the watch
func fitPRReport(rep hostapi.PRReport) hostapi.PRReport {
	rep.Log = strings.ReplaceAll(rep.Log, "\x00", "")
	for i, c := range rep.Comments {
		rep.Comments[i].Body = strings.ReplaceAll(c.Body, "\x00", "")
	}
	rep.Comments = slices.DeleteFunc(rep.Comments, func(c hostapi.PRComment) bool { return strings.TrimSpace(c.Body) == "" })

	for len(rep.Comments) > 0 && prReportSize(rep) > hostapi.MaxPRBody {
		rep.Comments = rep.Comments[1:]
	}
	if prReportSize(rep) > hostapi.MaxPRBody {
		rep.Log = ""
	}
	return rep
}

func prReportSize(rep hostapi.PRReport) int {
	data, err := hostapi.Marshal(rep)
	if err != nil {
		return 0
	}
	return len(data)
}

func (w *prWatch) failedLog(ctx context.Context, remote string, checks []forge.PRCheck, log *slog.Logger) string {
	for _, c := range checks {
		m := actionsRun.FindStringSubmatch(c.DetailsURL)
		if !failedCheck(c) || m == nil {
			continue
		}
		run, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			continue
		}
		text, err := w.forge.FailedLog(ctx, remote, run)
		if err != nil {
			log.Warn("could not read the failed log", "err", err)
			return ""
		}
		return text
	}
	return ""
}

func (w *prWatch) drop(p hoststate.PullRequest, log *slog.Logger) {
	if err := w.dir.DeletePR(p.Delivery); err != nil {
		log.Warn("could not remove the pull request", "err", err)
	}
}

// prReport maps what gh shows to the report, with only the comments not sent before; seen keeps only what gh still shows
func prReport(v *forge.PRView, seen []string) (rep hostapi.PRReport, grown []string) {
	rep = hostapi.PRReport{State: strings.ToLower(v.State), Conflict: v.Mergeable == "CONFLICTING",
		Review: strings.ToLower(cmp.Or(v.ReviewDecision, "none")), Checks: prChecks(v.Checks),
		Comments: []hostapi.PRComment{}}

	for _, r := range v.Reviews {
		if r.State == "CHANGES_REQUESTED" {
			rep.Reviewer = clip(r.Author.Login, maxPRAuthor)
		}
	}

	notes := slices.Concat(v.Reviews, v.Comments)
	seen = slices.DeleteFunc(slices.Clone(seen), func(id string) bool {
		return !slices.ContainsFunc(notes, func(n forge.PRNote) bool { return n.ID == id })
	})
	for _, n := range notes {
		if n.ID == "" || slices.Contains(seen, n.ID) {
			continue
		}
		seen = append(seen, n.ID)
		if strings.TrimSpace(n.Body) == "" || n.State == "APPROVED" || n.State == "DISMISSED" {
			continue
		}
		rep.Comments = append(rep.Comments, hostapi.PRComment{Author: clip(n.Author.Login, maxPRAuthor),
			Body: clip(n.Body, maxPRCommentBody)})
	}
	if n := len(rep.Comments); n > maxPRComments {
		rep.Comments = rep.Comments[n-maxPRComments:]
	}
	return rep, seen
}

func prChecks(checks []forge.PRCheck) hostapi.PRChecks {
	res := hostapi.PRChecks{State: "none", Failed: []string{}}
	pending := false
	for _, c := range checks {
		name := clip(cmp.Or(c.Name, c.Context), maxPRCheckName)
		switch {
		case failedCheck(c):
			if name != "" && !slices.Contains(res.Failed, name) && len(res.Failed) < maxPRChecks {
				res.Failed = append(res.Failed, name)
			}
		case c.Kind == "StatusContext" && (c.State == "PENDING" || c.State == "EXPECTED"),
			c.Kind != "StatusContext" && c.Status != "COMPLETED":
			pending = true
		}
	}

	switch {
	case len(res.Failed) > 0:
		res.State = "failure"
	case pending:
		res.State = "pending"
	case len(checks) > 0:
		res.State = "success"
	}
	return res
}

func failedCheck(c forge.PRCheck) bool {
	if c.Kind == "StatusContext" {
		return slices.Contains(failedOutcomes, c.State)
	}
	return c.Status == "COMPLETED" && slices.Contains(failedOutcomes, c.Conclusion)
}

func reportKey(rep hostapi.PRReport) string {
	rep.Comments, rep.Log = nil, ""
	b, _ := json.Marshal(rep) //nolint:errchkjson // plain strings and slices always encode
	return string(b)
}
