package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const waitFor = time.Minute

type peer struct {
	conn  *Conn
	out   *io.PipeWriter
	lines chan string
}

func newPeer(t *testing.T, h Handler, log *slog.Logger) *peer {
	t.Helper()
	agentOut, clientIn := io.Pipe()
	agentIn, agentStdin := io.Pipe()

	p := &peer{conn: New(agentOut, agentStdin, h, log), out: clientIn, lines: make(chan string, 64)}
	go func() {
		defer close(p.lines)
		sc := bufio.NewScanner(agentIn)
		for sc.Scan() {
			p.lines <- sc.Text()
		}
	}()

	t.Cleanup(func() {
		_ = clientIn.Close()
		_ = p.conn.Close()
		_ = agentIn.Close()
	})
	return p
}

func (p *peer) send(t *testing.T, line string) {
	t.Helper()
	_, err := io.WriteString(p.out, line+"\n")
	require.NoError(t, err)
}

func (p *peer) next(t *testing.T) string {
	t.Helper()
	select {
	case line, ok := <-p.lines:
		require.True(t, ok, "the client closed its output")
		return line
	case <-time.After(waitFor):
		require.FailNow(t, "no line from the client")
		return ""
	}
}

type recorder struct {
	mu      sync.Mutex
	updates []Update
	got     chan Update
	permit  func(ctx context.Context, p RequestPermissionParams) (PermissionOutcome, error)
}

func newRecorder() *recorder {
	return &recorder{got: make(chan Update, 64)}
}

func (r *recorder) SessionUpdate(_ string, u Update) {
	r.mu.Lock()
	r.updates = append(r.updates, u)
	r.mu.Unlock()
	r.got <- u
}

func (r *recorder) RequestPermission(ctx context.Context, p RequestPermissionParams) (PermissionOutcome, error) {
	return r.permit(ctx, p)
}

func (r *recorder) wait(t *testing.T) Update {
	t.Helper()
	select {
	case u := <-r.got:
		return u
	case <-time.After(waitFor):
		require.FailNow(t, "no update reached the handler")
		return nil
	}
}

func TestConn_Call(t *testing.T) {
	p := newPeer(t, newRecorder(), nil)

	type result struct {
		res PromptResult
		err error
	}
	first, second := make(chan result, 1), make(chan result, 1)
	call := func(out chan result) {
		var res PromptResult
		err := p.conn.Call(context.Background(), "session/prompt", map[string]string{"sessionId": "s"}, &res)
		out <- result{res, err}
	}

	go call(first)
	assert.Contains(t, p.next(t), `"id":1`)
	go call(second)
	assert.Contains(t, p.next(t), `"id":2`)

	p.send(t, `{"jsonrpc":"2.0","id":2,"result":{"stopReason":"cancelled"}}`)
	p.send(t, `{"jsonrpc":"2.0","id":1,"result":{"stopReason":"end_turn"}}`)

	r1, r2 := <-first, <-second
	require.NoError(t, r1.err)
	require.NoError(t, r2.err)
	assert.Equal(t, StopEndTurn, r1.res.StopReason)
	assert.Equal(t, StopCancelled, r2.res.StopReason)
}

func TestConn_RequestPermission(t *testing.T) {
	h := newRecorder()
	release := make(chan struct{})
	h.permit = func(ctx context.Context, p RequestPermissionParams) (PermissionOutcome, error) {
		select {
		case <-release:
			return Selected(p.Options[0].OptionID), nil
		case <-ctx.Done():
			return Cancelled(), nil
		}
	}
	p := newPeer(t, h, nil)

	p.send(t, `{"jsonrpc":"2.0","id":"r1","method":"session/request_permission","params":{"sessionId":"s",`+
		`"toolCall":{"toolCallId":"t1","title":"Run ls"},"options":[{"optionId":"allow","name":"Allow","kind":"allow_once"}]}}`)
	p.send(t, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s",`+
		`"update":{"sessionUpdate":"plan","entries":[{"content":"a","priority":"high","status":"pending"}]}}}`)
	assert.Equal(t, Plan{Entries: []PlanEntry{{Content: "a", Priority: "high", Status: "pending"}}}, h.wait(t))

	close(release)
	assert.JSONEq(t, `{"jsonrpc":"2.0","id":"r1","result":{"outcome":{"outcome":"selected","optionId":"allow"}}}`, p.next(t))

	h.permit = func(ctx context.Context, _ RequestPermissionParams) (PermissionOutcome, error) {
		<-ctx.Done()
		return Cancelled(), nil
	}
	p.send(t, `{"jsonrpc":"2.0","id":7,"method":"session/request_permission","params":{"sessionId":"s",`+
		`"toolCall":{"toolCallId":"t2"},"options":[{"optionId":"allow","name":"Allow","kind":"allow_once"}]}}`)
	p.send(t, `{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":7}}`)
	assert.JSONEq(t, `{"jsonrpc":"2.0","id":7,"result":{"outcome":{"outcome":"cancelled"}}}`, p.next(t))
}

func TestConn_RequestPermission_flood(t *testing.T) {
	h := newRecorder()
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	h.permit = func(_ context.Context, p RequestPermissionParams) (PermissionOutcome, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		<-release
		return Selected(p.Options[0].OptionID), nil
	}
	p := newPeer(t, h, nil)

	const total = 100
	go func() {
		for i := range total {
			_, _ = fmt.Fprintf(p.out, `{"jsonrpc":"2.0","id":%d,"method":"session/request_permission",`+
				`"params":{"sessionId":"s","toolCall":{"toolCallId":"t"},`+
				`"options":[{"optionId":"allow","name":"Allow","kind":"allow_once"}]}}`+"\n", i)
		}
	}()

	refused := 0
	for range total - maxInbound {
		var m inbound
		require.NoError(t, json.Unmarshal([]byte(p.next(t)), &m))
		require.NotNil(t, m.Error, "only refusals come back while the handlers wait")
		assert.Equal(t, CodeInternalError, m.Error.Code)
		refused++
	}
	assert.Equal(t, total-maxInbound, refused)
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return calls == maxInbound
	}, waitFor, time.Millisecond, "the handler never runs past the cap")

	close(release)
	for range maxInbound {
		assert.Contains(t, p.next(t), `"optionId":"allow"`)
	}
}

func TestConn_unknownTraffic(t *testing.T) {
	var logs bytes.Buffer
	h := newRecorder()
	p := newPeer(t, h, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))

	p.send(t, `npm warn exec The following package was not found and will be installed`)
	p.send(t, `npm warn deprecated something`)
	p.send(t, `{"jsonrpc":"2.0","method":"_zed/telemetry","params":{}}`)
	p.send(t, `{"jsonrpc":"2.0","id":3,"method":"fs/read_text_file","params":{"sessionId":"s","path":"/etc/passwd"}}`)

	assert.JSONEq(t, `{"jsonrpc":"2.0","id":3,"error":{"code":-32601,"message":"method not found: fs/read_text_file"}}`,
		p.next(t))
	assert.Equal(t, int64(2), p.conn.Skipped())
	assert.Equal(t, 1, strings.Count(logs.String(), "not JSON"))
}

func TestConn_Done(t *testing.T) {
	t.Run("eof", func(t *testing.T) {
		p := newPeer(t, newRecorder(), nil)

		errc := make(chan error, 1)
		go func() { errc <- p.conn.Call(context.Background(), "initialize", nil, nil) }()
		p.next(t)
		require.NoError(t, p.out.Close())

		select {
		case <-p.conn.Done():
		case <-time.After(waitFor):
			require.FailNow(t, "Done not closed on EOF")
		}
		require.NoError(t, p.conn.Err())
		require.ErrorIs(t, <-errc, ErrClosed)
		_, open := <-p.lines
		assert.False(t, open, "the agent's stdin stays open")
	})

	t.Run("line over the cap", func(t *testing.T) {
		p := newPeer(t, newRecorder(), nil)

		go func() {
			_, _ = io.WriteString(p.out, `{"jsonrpc":"2.0","method":"x","params":"`+strings.Repeat("a", maxLine)+"\"}\n")
		}()

		select {
		case <-p.conn.Done():
		case <-time.After(waitFor):
			require.FailNow(t, "Done not closed on a long line")
		}
		require.ErrorContains(t, p.conn.Err(), "over")
		_, open := <-p.lines
		assert.False(t, open, "the agent's stdin stays open")
	})
}

type crashingHandler struct{ recorder *recorder }

func (h crashingHandler) SessionUpdate(_ string, u Update) {
	if p, ok := u.(Plan); ok && len(p.Entries) == 0 {
		panic("bad update")
	}
	h.recorder.SessionUpdate("", u)
}

func (crashingHandler) RequestPermission(context.Context, RequestPermissionParams) (PermissionOutcome, error) {
	panic("bad request")
}

func TestConn_handlerCrash(t *testing.T) {
	h := crashingHandler{recorder: newRecorder()}
	p := newPeer(t, h, nil)

	p.send(t, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s",`+
		`"update":{"sessionUpdate":"plan","entries":[]}}}`)
	p.send(t, `{"jsonrpc":"2.0","id":4,"method":"session/request_permission","params":{"sessionId":"s",`+
		`"toolCall":{"toolCallId":"t1"},"options":[{"optionId":"allow","name":"Allow","kind":"allow_once"}]}}`)
	assert.JSONEq(t, `{"jsonrpc":"2.0","id":4,"error":{"code":-32603,"message":"internal error"}}`, p.next(t),
		"a crashing request is answered, so the agent never waits for it")

	p.send(t, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s",`+
		`"update":{"sessionUpdate":"plan","entries":[{"content":"a","priority":"high","status":"pending"}]}}}`)
	assert.Equal(t, Plan{Entries: []PlanEntry{{Content: "a", Priority: "high", Status: "pending"}}}, h.recorder.wait(t),
		"the connection reads on after a crash")
}
