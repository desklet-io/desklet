package host

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/acp"
	"github.com/desklet-io/desklet/internal/hostapi"
)

type wireEvent struct {
	Seq     int             `json:"seq"`
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload"`
}

type eventsAPI struct {
	runAPI
	mu      sync.Mutex
	fail    int
	status  int
	capped  bool
	batches [][]wireEvent
	sizes   []int
}

func (a *eventsAPI) Events(_ context.Context, _ string, evs []hostapi.Event) (hostapi.EventsResult, error) {
	body, err := hostapi.Marshal(struct {
		Events []hostapi.Event `json:"events"`
	}{evs})
	if err != nil {
		return hostapi.EventsResult{}, err
	}
	var req struct {
		Events []wireEvent `json:"events"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return hostapi.EventsResult{}, err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	a.batches = append(a.batches, req.Events)
	a.sizes = append(a.sizes, len(body))
	if a.fail > 0 {
		a.fail--
		return hostapi.EventsResult{}, &hostapi.APIError{Status: http.StatusBadGateway}
	}
	if a.status != 0 {
		return hostapi.EventsResult{}, &hostapi.APIError{Status: a.status}
	}
	return hostapi.EventsResult{Stored: len(evs), Capped: a.capped}, nil
}

func (a *eventsAPI) sent() []wireEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []wireEvent
	for _, b := range a.batches {
		out = append(out, b...)
	}
	return out
}

func (a *eventsAPI) batchLens() []int {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]int, 0, len(a.batches))
	for _, b := range a.batches {
		out = append(out, len(b))
	}
	return out
}

func newTestEvents(api *eventsAPI, workLog string) *events {
	e := newEvents(api, "run_1", workLog, time.Millisecond, slog.New(slog.DiscardHandler))
	e.every = time.Hour
	return e
}

func chunk(id, text string) acp.MessageChunk {
	return acp.MessageChunk{MessageID: id, Content: acp.ContentBlock{Type: "text", Text: text}}
}

func summary(evs []wireEvent) []string {
	out := make([]string, 0, len(evs))
	for _, e := range evs {
		out = append(out, e.Kind+" "+string(e.Payload))
	}
	return out
}

func TestEvents_messages(t *testing.T) {
	t.Parallel()

	many := make([]acp.Update, 0, 100)
	for range 100 {
		many = append(many, chunk("", "ab"))
	}

	tests := []struct {
		name    string
		updates []acp.Update
		want    []string
	}{
		{"chunks join into one event", many, []string{`message {"id":"m1","text":"` + strings.Repeat("ab", 100) + `"}`}},
		{"another update starts a new id", []acp.Update{chunk("", "Hel"), chunk("", "lo"),
			acp.ToolCall{ID: "call_1", Title: "Read", Status: "pending"}, chunk("", "Done")}, []string{
			`message {"id":"m1","text":"Hello"}`,
			`tool {"id":"call_1","title":"Read","status":"pending"}`,
			`message {"id":"m2","text":"Done"}`,
		}},
		{"a new messageId starts a new id", []acp.Update{chunk("a", "one"), chunk("a", " more"), chunk("b", "two")},
			[]string{`message {"id":"m1","text":"one more"}`, `message {"id":"m2","text":"two"}`}},
		{"an image", []acp.Update{acp.MessageChunk{Content: acp.ContentBlock{Type: "image"}}},
			[]string{`message {"id":"m1","text":"[an image]"}`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &eventsAPI{}
			e := newTestEvents(api, workLogFull)
			for _, u := range tt.updates {
				e.update(u)
			}
			e.flush(context.Background())

			sent := api.sent()
			assert.Equal(t, tt.want, summary(sent))
			for i, ev := range sent {
				assert.Equal(t, i+1, ev.Seq)
			}
		})
	}
}

func TestEvents_tool(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	root, home := filepath.Join(base, "work", "repo"), filepath.Join(base, "home", "ann")
	other := filepath.Join(base, "etc", "hosts")
	line := 7
	envOld, hidden := "A=1", textSecretDiff

	tests := []struct {
		name string
		call acp.ToolCall
		want toolPayload
	}{
		{"a path inside the folder is relative",
			acp.ToolCall{ID: "c", Locations: []acp.Location{{Path: filepath.Join(root, "src", "a.go"), Line: &line}}},
			toolPayload{ID: "c", Locations: []toolLocation{{Path: "src/a.go", Line: &line}}}},
		{"a relative path stays relative", acp.ToolCall{ID: "c", Locations: []acp.Location{{Path: "b.go"}}},
			toolPayload{ID: "c", Locations: []toolLocation{{Path: "b.go"}}}},
		{"a path under home is outside",
			acp.ToolCall{ID: "c", Locations: []acp.Location{{Path: filepath.Join(home, ".ssh", "config")}}},
			toolPayload{ID: "c", Locations: []toolLocation{{Path: "~/.ssh/config", Outside: true}}, Outside: true}},
		{"another path is absolute and outside",
			acp.ToolCall{ID: "c", Content: []acp.ToolContent{{Type: "diff", Path: other, NewText: "x"}}},
			toolPayload{ID: "c", Diffs: []toolDiff{{Path: other, NewText: "x"}}, Outside: true}},
		{"a command and the first text output",
			acp.ToolCall{ID: "c", Kind: "execute", RawInput: json.RawMessage(`{"command":["go","test"]}`),
				Content: []acp.ToolContent{
					{Type: "content", Content: &acp.ContentBlock{Type: "text", Text: "ok"}},
					{Type: "content", Content: &acp.ContentBlock{Type: "text", Text: "second"}},
				}},
			toolPayload{ID: "c", Kind: "execute", Command: "go test", Output: "ok"}},
		{"a Claude Code description is kept and not repeated as output",
			acp.ToolCall{ID: "c", Kind: "execute", RawInput: json.RawMessage(`{"command":"go test","description":"Run the tests"}`),
				Content: []acp.ToolContent{
					{Type: "content", Content: &acp.ContentBlock{Type: "text", Text: "Run the tests"}},
					{Type: "content", Content: &acp.ContentBlock{Type: "text", Text: "ok"}},
				}},
			toolPayload{ID: "c", Kind: "execute", Command: "go test", Description: "Run the tests", Output: "ok"}},
		{"a newer Claude Code command_description is kept and clipped",
			acp.ToolCall{ID: "c", Kind: "execute",
				RawInput: json.RawMessage(`{"command":"ls","command_description":"` + strings.Repeat("d", 250) + `"}`),
				Content:  []acp.ToolContent{{Type: "content", Content: &acp.ContentBlock{Type: "text", Text: strings.Repeat("d", 250)}}}},
			toolPayload{ID: "c", Kind: "execute", Command: "ls", Description: strings.Repeat("d", maxDescription)}},
		{"a key in a description is cut",
			acp.ToolCall{ID: "c", Kind: "execute",
				RawInput: json.RawMessage(`{"command":"ls","description":"Use ghp_` + ghToken + `"}`)},
			toolPayload{ID: "c", Kind: "execute", Command: "ls", Description: "Use ghp_[redacted]"}},
		{"keys in a command, a diff and an output are cut",
			acp.ToolCall{ID: "c", Title: "curl -H ghp_" + ghToken, RawInput: json.RawMessage(`{"command":"curl -H ghp_` + ghToken + `"}`),
				Content: []acp.ToolContent{
					{Type: "diff", Path: "a.go", NewText: "k := \"AKIAABCDEFGHIJKLMNOP\""},
					{Type: "content", Content: &acp.ContentBlock{Type: "text", Text: "token ghp_" + ghToken}},
				}},
			toolPayload{ID: "c", Title: "curl -H ghp_[redacted]", Command: "curl -H ghp_[redacted]", Output: "token ghp_[redacted]",
				Diffs: []toolDiff{{Path: "a.go", NewText: "k := \"AKIA[redacted]\""}}}},
		{"a Claude Code read_page call is titled with its address",
			acp.ToolCall{ID: "c", Title: "mcp__desklet__read_page",
				RawInput: json.RawMessage(`{"url":"https://example.com/a?k=ghp_` + ghToken + `"}`)},
			toolPayload{ID: "c", Title: "read_page https://example.com/a?k=ghp_[redacted]"}},
		{"a long read_page address loses its token before the title is clipped",
			acp.ToolCall{ID: "c", Title: "mcp__desklet__read_page",
				RawInput: json.RawMessage(`{"url":"https://example.com/` + strings.Repeat("a", 4049) + `?k=ghp_` + ghToken + `"}`)},
			toolPayload{ID: "c", Title: "read_page https://example.com/" + strings.Repeat("a", 4049) + "?k=ghp_[redacted]"}},
		{"a Codex read_page call is titled with its address",
			acp.ToolCall{ID: "c", Title: "mcp.desklet.read_page",
				RawInput: json.RawMessage(`{"server":"desklet","tool":"read_page","arguments":{"url":"https://example.com/b"}}`)},
			toolPayload{ID: "c", Title: "read_page https://example.com/b"}},
		{"another server's read_page keeps its title",
			acp.ToolCall{ID: "c", Title: "mcp__web__read_page", RawInput: json.RawMessage(`{"url":"https://example.com/c"}`)},
			toolPayload{ID: "c", Title: "mcp__web__read_page"}},
		{"a secret file's diff is not shown",
			acp.ToolCall{ID: "c", Content: []acp.ToolContent{{Type: "diff", Path: ".env", OldText: &envOld, NewText: "B=2"}}},
			toolPayload{ID: "c", Diffs: []toolDiff{{Path: ".env", OldText: &hidden, NewText: textSecretDiff}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &eventsAPI{}
			e := newTestEvents(api, workLogFull)
			e.root, e.home = root, home
			e.update(tt.call)
			e.flush(context.Background())

			sent := api.sent()
			require.Len(t, sent, 1)
			var got toolPayload
			require.NoError(t, json.Unmarshal(sent[0].Payload, &got))
			assert.Equal(t, tt.want, got)
		})
	}
}

const ghToken = "abcdefghijklmnopqrstuvwxyz0123456789"

func TestEvents_readPageAddressLater(t *testing.T) {
	t.Parallel()

	api := &eventsAPI{}
	e := newTestEvents(api, workLogFull)
	e.update(acp.ToolCall{ID: "c", Title: "mcp__desklet__read_page", Status: "pending", RawInput: json.RawMessage(`{}`)})
	e.update(acp.ToolCallUpdate{ID: "c", RawInput: json.RawMessage(`{"url":"https://example.com/a"}`)})
	e.update(acp.ToolCallUpdate{ID: "c", Status: "completed"})
	e.update(acp.ToolCallUpdate{ID: "d", RawInput: json.RawMessage(`{"url":"https://example.com/b"}`)})
	e.flush(context.Background())

	sent := api.sent()
	titles := make([]string, 0, len(sent))
	for _, ev := range sent {
		var p toolPayload
		require.NoError(t, json.Unmarshal(ev.Payload, &p))
		titles = append(titles, p.ID+" "+p.Title)
	}
	assert.Equal(t, []string{"c mcp__desklet__read_page", "c read_page https://example.com/a", "c ", "d "}, titles)
	assert.Empty(t, e.pages)
}

func TestEvents_reportPassQuiet(t *testing.T) {
	t.Parallel()

	api := &eventsAPI{}
	e := newTestEvents(api, workLogFull)
	e.update(chunk("m1", "first "))
	e.update(chunk("m2", "last words"))
	assert.Equal(t, "last words", e.lastMessage())

	e.startTurn(true)
	e.update(chunk("m3", `{"schema":`))
	e.update(chunk("m3", `1}`))
	e.flush(context.Background())

	assert.JSONEq(t, `{"schema":1}`, e.replyText())

	e.startTurn(true)
	e.update(chunk("m4", "Let me look."))
	e.update(chunk("m5", "The answer."))
	assert.Equal(t, "Let me look.\n\nThe answer.", e.replyText(), "messages of a turn are not glued together")
	assert.Equal(t, []string{`message {"id":"m1","text":"first "}`, `message {"id":"m2","text":"last words"}`},
		summary(api.sent()),
		"the report reply is not posted as work log messages")
}

func TestEvents_toolsOpen(t *testing.T) {
	t.Parallel()

	e := newTestEvents(&eventsAPI{}, workLogFull)
	e.update(acp.ToolCall{ID: "a"})
	e.update(acp.ToolCall{ID: "b", Status: "in_progress"})
	e.update(acp.ToolCallUpdate{ID: "a", Status: "completed"})
	assert.True(t, e.toolsOpen(), "a running tool keeps the turn from counting as idle")

	e.endTurn()
	assert.False(t, e.toolsOpen(), "a tool the agent left open must not switch off the idle stop for later turns")
}

func TestEvents_toolsOpenCap(t *testing.T) {
	t.Parallel()

	e := newTestEvents(&eventsAPI{}, workLogFull)
	for i := range maxOpenTools + 10 {
		e.track(fmt.Sprintf("t%d", i), "in_progress")
	}
	assert.Len(t, e.open, maxOpenTools, "an agent cannot grow the host's tool set without bound")

	e.track("t0", "completed")
	e.track("late", "pending")
	assert.True(t, e.open["late"], "a closed tool frees its slot")
}

func TestEvents_diffTruncated(t *testing.T) {
	t.Parallel()

	api := &eventsAPI{}
	e := newTestEvents(api, workLogFull)
	old := strings.Repeat("o", 100)
	e.update(acp.ToolCallUpdate{ID: "c", Content: []acp.ToolContent{
		{Type: "diff", Path: "a.txt", OldText: &old, NewText: strings.Repeat("é", 4000)},
	}})
	e.flush(context.Background())

	var p toolPayload
	require.NoError(t, json.Unmarshal(api.sent()[0].Payload, &p))
	require.Len(t, p.Diffs, 1)
	assert.True(t, p.Diffs[0].Truncated)
	assert.Len(t, p.Diffs[0].NewText, maxDiffText)
	assert.Equal(t, old, *p.Diffs[0].OldText)
}

func TestEvents_batches(t *testing.T) {
	tests := []struct {
		name   string
		output int
		count  int
		check  func(t *testing.T, api *eventsAPI)
	}{
		{"200 events go without waiting for the window", 0, 200, func(t *testing.T, api *eventsAPI) {
			assert.Equal(t, 200, api.batchLens()[0])
		}},
		{"512 KiB go without waiting for the window", maxOutputText, 140, func(t *testing.T, api *eventsAPI) {
			assert.Less(t, api.batchLens()[0], 140)
			api.mu.Lock()
			defer api.mu.Unlock()
			assert.LessOrEqual(t, api.sizes[0], batchBytes+64)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &eventsAPI{}
			e := newTestEvents(api, workLogFull)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go e.loop(ctx)

			for i := range tt.count {
				e.update(acp.ToolCall{ID: "c" + string(rune('a'+i%26)), Content: []acp.ToolContent{
					{Type: "content", Content: &acp.ContentBlock{Type: "text", Text: strings.Repeat("x", tt.output)}},
				}})
			}
			require.Eventually(t, func() bool { return len(api.batchLens()) > 0 }, runWait, time.Millisecond)
			tt.check(t, api)
		})
	}
}

func TestEvents_retrySameSeqs(t *testing.T) {
	t.Parallel()

	api := &eventsAPI{fail: 2}
	e := newTestEvents(api, workLogFull)
	e.status("one")
	e.status("two")
	e.flush(context.Background())

	require.Len(t, api.batches, 3)
	for _, b := range api.batches {
		assert.Equal(t, []int{1, 2}, []int{b[0].Seq, b[1].Seq})
	}
	assert.Empty(t, e.buf)
}

func TestEvents_localCap(t *testing.T) {
	t.Parallel()

	api := &eventsAPI{}
	e := newTestEvents(api, workLogFull)
	for range bufferEvents + 3 {
		e.status("busy")
	}
	e.flush(context.Background())
	e.status("after")
	e.flush(context.Background())

	sent := api.sent()
	require.Len(t, sent, bufferEvents+2)
	assert.Equal(t, `error {"text":"`+fmt.Sprintf(errorDroppedLog, 3, "updates")+`"}`, summary(sent[bufferEvents:])[0])
	assert.Equal(t, `status {"text":"after"}`, summary(sent)[bufferEvents+1])
	assert.Equal(t, bufferEvents+2, sent[bufferEvents+1].Seq)
}

func TestEvents_retryKeepsSentText(t *testing.T) {
	t.Parallel()

	api := &eventsAPI{fail: 1}
	e := newTestEvents(api, workLogFull)
	e.update(chunk("m", "hel"))
	_, err := e.send(context.Background())
	require.Error(t, err)
	e.update(chunk("m", "lo"))
	e.flush(context.Background())

	require.Len(t, api.batches, 2)
	assert.Equal(t, api.batches[0], api.batches[1][:1], "Desklet may have stored the first try under the same seq")
	assert.Equal(t, []string{`message {"id":"m1","text":"hel"}`, `message {"id":"m1","text":"lo"}`},
		summary(api.batches[1]))
}

func TestEvents_cappedStops(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		api      *eventsAPI
		wantGone bool
	}{
		{name: "capped", api: &eventsAPI{capped: true}},
		{name: "the run is gone", api: &eventsAPI{status: http.StatusNotFound}, wantGone: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newTestEvents(tt.api, workLogFull)
			gone := false
			e.gone = func() { gone = true }
			e.status("one")
			e.flush(context.Background())
			e.status("two")
			e.update(chunk("", "three"))
			e.flush(context.Background())

			assert.Equal(t, []string{`status {"text":"one"}`}, summary(tt.api.sent()))
			assert.Equal(t, tt.wantGone, gone, "a 404 means the desk was deleted, so the agent is stopped")
		})
	}
}

func TestEvents_reportSendsNothing(t *testing.T) {
	t.Parallel()

	api := &eventsAPI{}
	e := newTestEvents(api, "report")
	e.status("Started")
	e.update(chunk("", "hi"))
	e.update(acp.Usage{Used: 5, Size: 10})
	e.flush(context.Background())

	assert.Empty(t, api.batches)
	assert.Equal(t, map[string]any{"used": int64(5), "size": int64(10)}, e.lastUsage())
}
