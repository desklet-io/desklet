package host

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/acp"
	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/hostapi"
)

func (h *harness) answers(t *testing.T, run string, to func(hostapi.Answer)) {
	t.Helper()
	for _, c := range h.srv.Commands() {
		if c.Kind != hostapi.KindAnswer || c.Run != run || h.delivered[c.Seq] {
			continue
		}
		h.delivered[c.Seq] = true
		var a hostapi.Answer
		require.NoError(t, json.Unmarshal(c.Payload, &a))
		to(a)
	}
}

func (h *harness) waitRequests(t *testing.T, run string, n int) []fakedesklet.RunRequest {
	t.Helper()
	require.Eventually(t, func() bool { return len(h.srv.Run(run).Requests) == n }, runWait, time.Millisecond)
	return h.srv.Run(run).Requests
}

func newRequestsRun(t *testing.T) (*harness, string, *requests) {
	t.Helper()
	h := newHarness(t)
	run := h.srv.StartRun(fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Ask"}})
	_, err := h.api.RunState(context.Background(), run, hostapi.RunStateReq{State: stateRunning})
	require.NoError(t, err)

	log := slog.New(slog.DiscardHandler)
	ev := newEvents(h.api, run, workLogFull, time.Millisecond, log)
	ev.setRoot(h.repo)
	q := newRequests(h.api, run, "Fake agent", ev, time.Millisecond, log, nil)
	t.Cleanup(q.stop)
	return h, run, q
}

func permissionParams(title string, opts ...acp.PermissionOption) acp.RequestPermissionParams {
	if opts == nil {
		opts = []acp.PermissionOption{
			{OptionID: "allow", Name: "Allow", Kind: "allow_once"},
			{OptionID: "reject", Name: "Reject", Kind: "reject_once"},
		}
	}
	return acp.RequestPermissionParams{ToolCall: acp.ToolCallUpdate{ID: "call_1", Title: title, Kind: "edit"}, Options: opts}
}

func ask(ctx context.Context, q *requests, title string) <-chan acp.PermissionOutcome {
	out := make(chan acp.PermissionOutcome, 1)
	go func() { out <- q.permission(ctx, permissionParams(title)) }()
	return out
}

func outcome(t *testing.T, ch <-chan acp.PermissionOutcome) acp.PermissionOutcome {
	t.Helper()
	select {
	case o := <-ch:
		return o
	case <-time.After(runWait):
		t.Fatal("the permission request was not answered")
		return acp.PermissionOutcome{}
	}
}

func waitPosted(t *testing.T, q *requests) {
	t.Helper()
	require.Eventually(t, func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		return len(q.queue) > 0 && q.queue[0].id != ""
	}, runWait, time.Millisecond, "the host never got the request's id")
}

func queued(q *requests) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.queue)
}

func requestEvents(t *testing.T, q *requests, h *harness, run string) []string {
	t.Helper()
	q.events.flush(context.Background())
	var out []string
	for _, e := range h.srv.Run(run).Events {
		if e.Kind != "request" {
			continue
		}
		var p requestPayload
		require.NoError(t, json.Unmarshal(e.Payload, &p))
		out = append(out, strings.TrimSuffix(p.Title+" "+p.State+" "+p.Option, " "))
	}
	return out
}

func TestRequests_queue(t *testing.T) {
	t.Parallel()

	h, run, q := newRequestsRun(t)
	ctx := context.Background()

	first := ask(ctx, q, "Edit a.go")
	waitPosted(t, q)
	second := ask(ctx, q, "Run tests")
	require.Eventually(t, func() bool { return queued(q) == 2 }, runWait, time.Millisecond)
	assert.Len(t, h.srv.Run(run).Requests, 1, "the server keeps one pending request per run")

	h.srv.Answer(run, "p1", "allow", "")
	h.answers(t, run, q.answer)
	assert.Equal(t, acp.Selected("allow"), outcome(t, first))

	reqs := h.waitRequests(t, run, 2)
	waitPosted(t, q)
	assert.Equal(t, "p2", reqs[1].Ref)
	h.srv.Answer(run, "p2", "maybe", "")
	h.answers(t, run, q.answer)
	assert.Equal(t, acp.Cancelled(), outcome(t, second), "an option the agent did not offer")

	assert.Equal(t, []string{"Edit a.go pending", "Edit a.go answered allow", "Run tests pending", "Run tests canceled"},
		requestEvents(t, q, h, run))
}

func TestRequests_queueCap(t *testing.T) {
	t.Parallel()

	h, run, q := newRequestsRun(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	for i := range maxQueued {
		ask(ctx, q, fmt.Sprintf("Edit %d", i))
	}
	require.Eventually(t, func() bool { return queued(q) == maxQueued }, runWait, time.Millisecond)

	assert.Equal(t, acp.Cancelled(), outcome(t, ask(ctx, q, "One too many")))
	assert.Equal(t, acp.Cancelled(), outcome(t, ask(ctx, q, "Two too many")))
	assert.Equal(t, maxQueued, queued(q), "the queued requests stay")

	q.events.flush(context.Background())
	assert.Equal(t, 1, strings.Count(eventTexts(t, h.srv.Run(run), "error"), "more permissions at once"),
		"one error per run, not one per declined request")
}

func TestRequests_conflict(t *testing.T) {
	t.Parallel()

	h, run, q := newRequestsRun(t)
	ctx := context.Background()

	first := ask(ctx, q, "A")
	h.waitRequests(t, run, 1)
	second := ask(ctx, q, "B")
	third := ask(ctx, q, "C")
	require.Eventually(t, func() bool { return queued(q) == 3 }, runWait, time.Millisecond)

	q.answer(hostapi.Answer{Ref: "p1", Answer: hostapi.AnswerValue{Option: "allow"}})
	assert.Equal(t, acp.Selected("allow"), outcome(t, first))

	assert.Equal(t, acp.Cancelled(), outcome(t, second), "the server still has p1 pending and answers 409")
	assert.Equal(t, acp.Cancelled(), outcome(t, third))
	assert.Zero(t, queued(q))
}

func TestRequests_stop(t *testing.T) {
	t.Parallel()

	h, run, q := newRequestsRun(t)
	ctx := context.Background()

	first := ask(ctx, q, "A")
	waitPosted(t, q)
	second := ask(ctx, q, "B")
	require.Eventually(t, func() bool { return queued(q) == 2 }, runWait, time.Millisecond)

	q.stop()
	assert.Equal(t, acp.Cancelled(), outcome(t, first))
	assert.Equal(t, acp.Cancelled(), outcome(t, second))
	assert.Equal(t, acp.Cancelled(), outcome(t, ask(ctx, q, "C")), "a stopped run asks no one")

	assert.Len(t, h.srv.Run(run).Requests, 1)
	assert.Equal(t, []string{"A pending", "A canceled"}, requestEvents(t, q, h, run))
}

func TestRequests_options(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("x", maxOptionID+1)
	tests := []struct {
		name string
		opts []acp.PermissionOption
		want []string
	}{
		{"unknown kinds and long ids left out", []acp.PermissionOption{
			{OptionID: "a", Name: "Allow", Kind: "allow_once"},
			{OptionID: "m", Name: "Maybe", Kind: "maybe"},
			{OptionID: long, Name: "Long", Kind: "reject_once"},
			{OptionID: "r", Kind: "reject_always"},
		}, []string{"a:Allow:allow_once", "r:r:reject_always"}},
		{"at most six", func() []acp.PermissionOption {
			out := make([]acp.PermissionOption, 0, 8)
			for i := range 8 {
				out = append(out, acp.PermissionOption{OptionID: fmt.Sprint(i), Name: "n", Kind: "allow_once"})
			}
			return out
		}(), []string{"0:n:allow_once", "1:n:allow_once", "2:n:allow_once", "3:n:allow_once", "4:n:allow_once",
			"5:n:allow_once"}},
		{"none valid", []acp.PermissionOption{{OptionID: "m", Name: "Maybe", Kind: "maybe"}}, nil},
	}

	_, _, q := newRequestsRun(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, ok := q.build(permissionParams("Edit", tt.opts...))
			require.Equal(t, tt.want != nil, ok)
			var got []string
			for _, o := range req.Body.Options {
				got = append(got, o.ID+":"+o.Label+":"+o.Kind)
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestRequests_noOptions(t *testing.T) {
	t.Parallel()

	h, run, q := newRequestsRun(t)

	out := q.permission(context.Background(), permissionParams("Edit", acp.PermissionOption{OptionID: "m", Kind: "maybe"}))
	assert.Equal(t, acp.Cancelled(), out)

	q.events.flush(context.Background())
	v := h.srv.Run(run)
	assert.Empty(t, v.Requests)
	assert.Contains(t, eventTexts(t, v, "error"), "Fake agent asked for a permission with no choice")
}

func TestRequests_pathsTrimmed(t *testing.T) {
	t.Parallel()

	_, _, q := newRequestsRun(t)
	root := q.events.root

	p := permissionParams("Edit")
	for i := range 30 {
		p.ToolCall.Locations = append(p.ToolCall.Locations,
			acp.Location{Path: fmt.Sprintf("%s/%02d-%s", root, i, strings.Repeat("d", 1000))})
	}
	req, ok := q.build(p)
	require.True(t, ok)

	assert.LessOrEqual(t, bodySize(req.Body), maxRequestBody)
	require.NotEmpty(t, req.Body.Paths)
	assert.Less(t, len(req.Body.Paths), maxRequestPaths)
	assert.True(t, strings.HasPrefix(req.Body.Paths[0].Path, "00-"), "paths are relative to the working folder")
	assert.Len(t, req.Body.Options, 2)
}

func TestRunner_permission(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Edit",
		Instruction: "#fake ask Edit a.go\n#fake withdraw\n#fake ask Edit b.go"}}, false)

	reqs := h.waitRequests(t, run, 2)
	assert.Equal(t, fakedesklet.RequestWithdrawn, reqs[0].State, "the host withdraws what the agent stopped asking")
	assert.Equal(t, "Edit b.go", reqs[1].Title, "the next request needs no answer to the withdrawn one")

	h.srv.Answer(run, "p2", "allow", "")
	h.answers(t, run, r.answer)
	waitRun(t, r)

	v := h.srv.Run(run)
	assert.Equal(t, fakedesklet.RunFinished, v.State)
	assert.Equal(t, "cancelledallowed", strings.ReplaceAll(eventTexts(t, v, "message"), "|", ""))
}

func TestRequests_withdrawAfterAnswer(t *testing.T) {
	t.Parallel()

	h, run, q := newRequestsRun(t)
	ctx, cancel := context.WithCancel(context.Background())

	first := ask(ctx, q, "A")
	waitPosted(t, q)
	h.srv.Answer(run, "p1", "allow", "")
	cancel()
	assert.Equal(t, acp.Cancelled(), outcome(t, first), "the agent stopped asking before the answer came")

	second := ask(context.Background(), q, "B")
	require.Eventually(t, func() bool { return queued(q) == 2 }, runWait, time.Millisecond)
	require.Eventually(t, func() bool {
		return slices.ContainsFunc(h.srv.Run(run).Posts, func(p fakedesklet.Post) bool { return p.Route == "withdraw" })
	}, runWait, time.Millisecond, "the host withdraws on a cancel")
	assert.Len(t, h.srv.Run(run).Requests, 1, "the answered request still holds the queue")

	h.answers(t, run, q.answer)
	reqs := h.waitRequests(t, run, 2)
	assert.Equal(t, fakedesklet.RequestAnswered, reqs[0].State, "a withdraw never undoes an answer")

	h.srv.Answer(run, "p2", "allow", "")
	h.answers(t, run, q.answer)
	assert.Equal(t, acp.Selected("allow"), outcome(t, second))
}

func TestRequests_reportPass(t *testing.T) {
	t.Parallel()

	h, run, q := newRequestsRun(t)
	p := permissionParams("export T=ghp_" + ghToken)
	p.ToolCall.RawInput = json.RawMessage(`{"command":"export T=ghp_` + ghToken + `"}`)
	req, ok := q.build(p)
	require.True(t, ok)
	assert.Equal(t, "export T=ghp_[redacted]", req.Body.Command, "a key never reaches the request card")
	assert.Equal(t, "export T=ghp_[redacted]", req.Title, "the title is often the command itself")

	q.setDeny(true)
	assert.Equal(t, acp.Selected("reject"), q.permission(context.Background(), p))
	q.events.flush(context.Background())
	assert.Empty(t, h.srv.Run(run).Requests, "nothing is asked while the report is written")
	assert.Contains(t, eventTexts(t, h.srv.Run(run), "error"), "while it wrote the report")
}

func TestRequests_stopAsking(t *testing.T) {
	t.Parallel()

	h, run, q := newRequestsRun(t)
	ctx := context.Background()

	first := ask(ctx, q, "A")
	waitPosted(t, q)
	second := ask(ctx, q, "B")
	require.Eventually(t, func() bool { return queued(q) == 2 }, runWait, time.Millisecond)
	third := make(chan acp.PermissionOutcome, 1)
	go func() {
		third <- q.permission(ctx, permissionParams("C", acp.PermissionOption{OptionID: "always", Name: "Always", Kind: "allow_always"},
			acp.PermissionOption{OptionID: "reject", Name: "Reject", Kind: "reject_once"}))
	}()
	require.Eventually(t, func() bool { return queued(q) == 3 }, runWait, time.Millisecond)

	stop := hostapi.Answer{Ref: "p1", Answer: hostapi.AnswerValue{Option: "allow", StopAsking: true}}
	assert.False(t, q.allows(hostapi.Answer{Ref: "p1", Answer: hostapi.AnswerValue{Option: "reject"}}), "only an allow stops asking")
	require.True(t, q.allows(stop))
	h.srv.AnswerStopAsking(run, "p1", "allow")
	h.answers(t, run, q.answer)
	assert.Equal(t, acp.Selected("allow"), outcome(t, first))
	assert.Equal(t, acp.Selected("allow"), outcome(t, second), "a queued request is allowed without asking")

	reqs := h.waitRequests(t, run, 2)
	assert.Equal(t, "C", reqs[1].Title, "a request with no allow-once choice is still asked")
	h.srv.Answer(run, "p3", "reject", "")
	h.answers(t, run, q.answer)
	assert.Equal(t, acp.Selected("reject"), outcome(t, third))
	assert.Equal(t, []string{"A", "B"}, q.allowedTitles())

	q.setDeny(true)
	assert.False(t, q.allows(stop), "a run that denies requests, such as an ask run, never stops asking")
}

func TestRequests_visibleText(t *testing.T) {
	t.Parallel()

	_, _, q := newRequestsRun(t)

	p := permissionParams("Run \u202ehs.tset")
	p.ToolCall.RawInput = json.RawMessage(`{"command":"rm -rf \u202e/ \u200b#"}`)
	req, ok := q.build(p)
	require.True(t, ok)

	assert.Equal(t, "Run hs.tset", req.Title)
	assert.Equal(t, "rm -rf / #", req.Body.Command)
}
