package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/desklet-io/desklet/internal/acp"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/report"
	"github.com/desklet-io/desklet/internal/review"
)

const (
	maxRequestTitle   = 200
	maxRequestCommand = 4 << 10
	maxRequestText    = 2 << 10
	maxRequestPaths   = 20
	maxRequestBody    = 16 << 10
	maxOptions        = 6
	maxOptionID       = 64
	maxOptionLabel    = 120
	maxQueued         = 32
	errorNoOptions    = "%s asked for a permission with no choice Desklet can show, so it was declined."
	errorDenied       = "%s asked for a permission while it wrote the report, so it was declined."
	errorAskDenied    = "Denied %s: a question cannot change anything."
	errorTooMany      = "%s asked for more permissions at once than Desklet keeps; the rest were declined."

	requestPending  = "pending"
	requestAnswered = "answered"
	requestCanceled = "canceled"
)

var optionKinds = []string{"allow_once", "allow_always", "reject_once", "reject_always"}

type requestPayload struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	State  string `json:"state"`
	Option string `json:"option,omitempty"`
}

type request struct {
	req       hostapi.RequestReq
	id        string
	posted    bool
	withdrawn bool
	reply     chan acp.PermissionOutcome
}

type requests struct {
	api     runAPI
	run     string
	name    string
	events  *events
	backoff time.Duration
	log     *slog.Logger
	gone    func()

	ctx    context.Context
	cancel context.CancelFunc

	mu       sync.Mutex
	n        int
	queue    []*request
	overflow bool
	closed   bool
	deny     bool
	ask      bool
	allowed  []string
}

func newRequests(api runAPI, run, name string, ev *events, backoff time.Duration, log *slog.Logger,
	gone func()) *requests {
	ctx, cancel := context.WithCancel(context.Background())
	return &requests{api: api, run: run, name: name, events: ev, backoff: backoff, log: log, gone: gone,
		ctx: ctx, cancel: cancel}
}

func (q *requests) permission(ctx context.Context, p acp.RequestPermissionParams) acp.PermissionOutcome {
	req, ok := q.build(p)
	if !ok {
		q.events.error(fmt.Sprintf(errorNoOptions, q.name))
		return acp.Cancelled()
	}

	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return acp.Cancelled()
	}
	if q.deny {
		ask := q.ask
		q.mu.Unlock()
		if ask {
			q.events.error(fmt.Sprintf(errorAskDenied, req.Title))
		} else {
			q.events.error(fmt.Sprintf(errorDenied, q.name))
		}
		return rejectOnce(req)
	}
	if len(q.queue) >= maxQueued {
		first := !q.overflow
		q.overflow = true
		q.mu.Unlock()
		if first {
			q.events.error(fmt.Sprintf(errorTooMany, q.name))
		}
		return acp.Cancelled()
	}
	q.n++
	req.Ref = "p" + strconv.Itoa(q.n)
	rq := &request{req: req, reply: make(chan acp.PermissionOutcome, 1)}
	q.queue = append(q.queue, rq)
	q.mu.Unlock()
	q.next()

	select {
	case out := <-rq.reply:
		return out
	case <-ctx.Done():
		return q.withdraw(rq)
	}
}

func (q *requests) build(p acp.RequestPermissionParams) (hostapi.RequestReq, bool) {
	tc := p.ToolCall
	cmdText := clipBytes(review.Redact(report.Visible(command(tc.RawInput))), maxRequestCommand)
	body := hostapi.RequestBody{Tool: tc.Kind, Command: cmdText}

	for _, o := range p.Options {
		if len(body.Options) == maxOptions {
			break
		}
		if !slices.Contains(optionKinds, o.Kind) || o.OptionID == "" || len([]rune(o.OptionID)) > maxOptionID {
			continue
		}
		label := strings.TrimSpace(o.Name)
		if label == "" {
			label = o.OptionID
		}
		body.Options = append(body.Options, hostapi.Option{ID: o.OptionID, Label: clip(label, maxOptionLabel), Kind: o.Kind})
	}
	if len(body.Options) == 0 {
		return hostapi.RequestReq{}, false
	}

	for _, l := range tc.Locations {
		body.Paths = q.addPath(body.Paths, l.Path, l.Line)
	}
	for _, c := range tc.Content {
		switch {
		case c.Type == "diff":
			body.Paths = q.addPath(body.Paths, c.Path, nil)
		case c.Type == "content" && c.Content != nil && c.Content.Type == "text" && body.Text == "":
			body.Text = clipBytes(review.Redact(c.Content.Text), maxRequestText)
		}
	}
	for len(body.Paths) > 0 && bodySize(body) > maxRequestBody {
		body.Paths = body.Paths[:len(body.Paths)-1]
	}

	title := clip(review.Redact(strings.TrimSpace(report.Visible(tc.Title))), maxRequestTitle)
	if title == "" {
		title = "Allow " + cmp.Or(tc.Kind, "a tool")
	}
	return hostapi.RequestReq{Kind: "permission", Title: title, Body: body}, true
}

func (q *requests) addPath(paths []hostapi.Location, p string, line *int) []hostapi.Location {
	if p == "" || len(paths) == maxRequestPaths {
		return paths
	}
	path, outside := q.events.location(p)
	loc := hostapi.Location{Path: path, Outside: outside}
	if line != nil {
		loc.Line = *line
	}
	return append(paths, loc)
}

func rejectOnce(req hostapi.RequestReq) acp.PermissionOutcome {
	for _, o := range req.Body.Options {
		if o.Kind == "reject_once" {
			return acp.Selected(o.ID)
		}
	}
	return acp.Cancelled()
}

func bodySize(b hostapi.RequestBody) int {
	data, err := hostapi.Marshal(b)
	if err != nil {
		return 0
	}
	return len(data)
}

func (q *requests) next() {
	q.mu.Lock()
	if q.closed || len(q.queue) == 0 || q.queue[0].posted {
		q.mu.Unlock()
		return
	}
	rq := q.queue[0]
	rq.posted = true
	q.mu.Unlock()

	go q.post(rq)
}

func (q *requests) post(rq *request) {
	res, err := q.send(rq.req)

	q.mu.Lock()
	var ae *hostapi.APIError
	isAPI := errors.As(err, &ae)
	switch {
	case q.closed:
	case err == nil:
		rq.id = res.ID
		if slices.Contains(q.queue, rq) {
			q.note(rq, requestPending, "")
			if rq.withdrawn {
				q.note(rq, requestCanceled, "")
				go q.retract(rq)
			}
		}
	case isAPI && (ae.Status == http.StatusConflict || ae.Status == http.StatusNotFound):
		q.log.Info("Desklet refused a permission request", "err", err)
		q.cancelAll()
	default:
		q.log.Warn("could not post a permission request", "err", err)
		if i := slices.Index(q.queue, rq); i >= 0 {
			q.queue = slices.Delete(q.queue, i, i+1)
			rq.reply <- acp.Cancelled()
		}
	}
	q.mu.Unlock()

	if isAPI && ae.Status == http.StatusNotFound && q.gone != nil {
		q.gone()
	}
	q.next()
}

func (q *requests) send(req hostapi.RequestReq) (hostapi.RequestResult, error) {
	var res hostapi.RequestResult
	err := retryPost(q.ctx, q.backoff, q.log, func(ctx context.Context) error {
		var err error
		res, err = q.api.Request(ctx, q.run, req)
		return err
	})
	return res, err
}

func (q *requests) allows(a hostapi.Answer) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.deny || len(q.queue) == 0 || !q.queue[0].posted || q.queue[0].withdrawn || q.queue[0].req.Ref != a.Ref {
		return false
	}
	return slices.ContainsFunc(q.queue[0].req.Body.Options, func(o hostapi.Option) bool {
		return o.ID == a.Answer.Option && (o.Kind == "allow_once" || o.Kind == "allow_always")
	})
}

func (q *requests) answer(a hostapi.Answer) {
	q.mu.Lock()
	if len(q.queue) == 0 || !q.queue[0].posted || q.queue[0].req.Ref != a.Ref {
		q.mu.Unlock()
		q.log.Debug("dropped an answer to an unknown request", "ref", a.Ref)
		return
	}

	rq := q.queue[0]
	q.queue = q.queue[1:]
	if rq.id == "" {
		rq.id = a.Request
	}
	if !rq.withdrawn {
		out, state := acp.Cancelled(), requestCanceled
		if i := slices.IndexFunc(rq.req.Body.Options, func(o hostapi.Option) bool { return o.ID == a.Answer.Option }); i >= 0 {
			out, state = acp.Selected(a.Answer.Option), requestAnswered
			if kind := rq.req.Body.Options[i].Kind; kind == "allow_once" || kind == "allow_always" {
				q.allowed = append(q.allowed, rq.req.Title)
			}
		}
		q.note(rq, state, out.OptionID)
		rq.reply <- out
	}
	if a.Answer.StopAsking && !q.deny {
		q.allowQueued()
	}
	q.mu.Unlock()

	q.next()
}

func (q *requests) allowQueued() {
	q.queue = slices.DeleteFunc(q.queue, func(rq *request) bool {
		i := slices.IndexFunc(rq.req.Body.Options, func(o hostapi.Option) bool { return o.Kind == "allow_once" })
		if rq.posted || i < 0 {
			return false
		}
		q.allowed = append(q.allowed, rq.req.Title)
		rq.reply <- acp.Selected(rq.req.Body.Options[i].ID)
		return true
	})
}

func (q *requests) withdraw(rq *request) acp.PermissionOutcome {
	q.mu.Lock()
	defer q.mu.Unlock()

	i := slices.Index(q.queue, rq)
	switch {
	case i < 0:
		return <-rq.reply
	case rq.posted:
		rq.withdrawn = true
		if rq.id != "" && !q.closed {
			q.note(rq, requestCanceled, "")
			go q.retract(rq)
		}
	default:
		q.queue = slices.Delete(q.queue, i, i+1)
	}
	return acp.Cancelled()
}

// an answer that won the race still arrives as a command and pops the request in answer
func (q *requests) retract(rq *request) {
	var res hostapi.RequestResult
	err := retryPost(q.ctx, q.backoff, q.log, func(ctx context.Context) error {
		var err error
		res, err = q.api.Withdraw(ctx, q.run, rq.req.Ref)
		return err
	})
	if err != nil {
		q.log.Warn("could not withdraw a permission request; it waits for its answer", "err", err)
		return
	}
	if res.State == requestAnswered {
		return
	}

	q.mu.Lock()
	if i := slices.Index(q.queue, rq); i >= 0 && !q.closed {
		q.queue = slices.Delete(q.queue, i, i+1)
	}
	q.mu.Unlock()
	q.next()
}

func (q *requests) setDeny(deny bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.deny = deny
}

func (q *requests) allowedTitles() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.allowed)
}

func (q *requests) withdrawnPending() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.ContainsFunc(q.queue, func(rq *request) bool { return rq.withdrawn })
}

func (q *requests) busy() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.ContainsFunc(q.queue, func(rq *request) bool { return !rq.withdrawn })
}

func (q *requests) stop() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.cancel()
	q.cancelAll()
}

func (q *requests) cancelAll() {
	for _, rq := range q.queue {
		if rq.withdrawn {
			continue
		}
		if rq.id != "" {
			q.note(rq, requestCanceled, "")
		}
		rq.reply <- acp.Cancelled()
	}
	q.queue = nil
}

func (q *requests) note(rq *request, state, option string) {
	q.events.add("request", requestPayload{ID: rq.id, Title: rq.req.Title, State: state, Option: option})
}
