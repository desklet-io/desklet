package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"

	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/gateway/mocks"
)

type upstreamCall struct {
	header http.Header
	body   string
}

type upstream struct {
	*httptest.Server
	mu     sync.Mutex
	calls  []upstreamCall
	status func(auth string) int
}

func newUpstream(t *testing.T, status func(auth string) int) *upstream {
	t.Helper()
	u := &upstream{status: status}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.calls = append(u.calls, upstreamCall{header: r.Header.Clone(), body: string(body)})
		u.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-1")
		w.Header().Set("Set-Cookie", "a=b")
		w.WriteHeader(u.status(r.Header.Get("Authorization")))
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *upstream) Calls() []upstreamCall {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]upstreamCall(nil), u.calls...)
}

func tokens(fresh string) *mocks.TokenSourceMock {
	return &mocks.TokenSourceMock{
		TokenFunc:   func(context.Context) (string, error) { return "at_old", nil },
		RefreshFunc: func(context.Context, string) (string, error) { return fresh, nil },
	}
}

const testSession = "0000000000000000001-test"

func startGateway(t *testing.T, endpoint string, ts TokenSource) *Gateway {
	t.Helper()
	g := New(Opts{Endpoint: endpoint, Tokens: ts, Session: testSession})
	g.Start(t.Context())
	return g
}

func add(t *testing.T, g *Gateway, run string, model *Model) URLs {
	t.Helper()
	urls, err := g.Add(run, model)
	require.NoError(t, err)
	return urls
}

func portURL(port int) string {
	return "http://127.0.0.1:" + strconv.Itoa(port)
}

type response struct {
	status int
	header http.Header
	body   string
}

func post(t *testing.T, method, u string, hdr map[string]string, body string) response {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u, strings.NewReader(body))
	require.NoError(t, err)
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return response{status: resp.StatusCode, header: resp.Header, body: string(b)}
}

func TestGateway_forward(t *testing.T) {
	up := newUpstream(t, func(string) int { return http.StatusOK })
	g := startGateway(t, up.URL+"/mcp", tokens("at_new"))
	urls := add(t, g, "run_1", nil)
	u := urls.MCP
	assert.True(t, strings.HasPrefix(u, portURL(urls.Port)+"/mcp/"))

	resp := post(t, http.MethodPost, u, map[string]string{
		"Authorization":        "Bearer agent-own",
		"Content-Type":         "application/json",
		"Accept":               "application/json, text/event-stream",
		"Mcp-Protocol-Version": "2025-06-18",
		"Mcp-Session-Id":       "sess-1",
		"Cookie":               "x=y",
	}, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)

	require.Equal(t, http.StatusOK, resp.status)
	assert.JSONEq(t, `{"ok":true}`, resp.body)
	assert.Equal(t, "sess-1", resp.header.Get("Mcp-Session-Id"))
	assert.Empty(t, resp.header.Get("Set-Cookie"))

	calls := up.Calls()
	require.Len(t, calls, 1)
	h := calls[0].header
	assert.Equal(t, "Bearer at_old", h.Get("Authorization"))
	assert.Equal(t, "run_1", h.Get(RunHeader))
	assert.Equal(t, "2025-06-18", h.Get("Mcp-Protocol-Version"))
	assert.Equal(t, "sess-1", h.Get("Mcp-Session-Id"))
	assert.Equal(t, "application/json, text/event-stream", h.Get("Accept"))
	assert.Empty(t, h.Get("Cookie"))
	assert.Equal(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, calls[0].body)
}

func TestGateway_refusals(t *testing.T) {
	up := newUpstream(t, func(string) int { return http.StatusOK })
	g := startGateway(t, up.URL+"/mcp", tokens("at_new"))
	first := add(t, g, "run_1", nil)
	live, base := first.MCP, portURL(first.Port)

	tests := []struct {
		name, method, url string
		hdr               map[string]string
		body              string
		status            int
	}{
		{name: "an unknown secret", method: http.MethodPost, url: base + "/mcp/nope", status: http.StatusNotFound},
		{name: "another path", method: http.MethodPost, url: base + "/mcp", status: http.StatusNotFound},
		{name: "GET", method: http.MethodGet, url: live, status: http.StatusMethodNotAllowed},
		{name: "an Origin header", method: http.MethodPost, url: live,
			hdr: map[string]string{"Origin": "http://evil.example"}, status: http.StatusForbidden},
		{name: "a foreign Host", method: http.MethodPost, url: live,
			hdr: map[string]string{"Host": "localhost:" + strconv.Itoa(first.Port)}, status: http.StatusForbidden},
		{name: "a body over 16 MiB", method: http.MethodPost, url: live, body: strings.Repeat("x", maxBody+1),
			status: http.StatusRequestEntityTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.status, post(t, tt.method, tt.url, tt.hdr, tt.body).status)
		})
	}
	assert.Empty(t, up.Calls())
}

func TestGateway_unauthorized(t *testing.T) {
	tests := []struct {
		name   string
		fresh  string
		status int
		auths  []string
	}{
		{name: "a fresh token passes", fresh: "at_new", status: http.StatusOK,
			auths: []string{"Bearer at_old", "Bearer at_new"}},
		{name: "a second 401 answers 503", fresh: "at_stale", status: http.StatusServiceUnavailable,
			auths: []string{"Bearer at_old", "Bearer at_stale"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			up := newUpstream(t, func(auth string) int {
				if auth == "Bearer at_new" {
					return http.StatusOK
				}
				return http.StatusUnauthorized
			})
			ts := tokens(tt.fresh)
			g := startGateway(t, up.URL+"/mcp", ts)

			assert.Equal(t, tt.status, post(t, http.MethodPost, add(t, g, "run_1", nil).MCP, nil, `{}`).status)

			calls := up.Calls()
			auths := make([]string, 0, len(calls))
			for _, c := range calls {
				auths = append(auths, c.header.Get("Authorization"))
			}
			assert.Equal(t, tt.auths, auths)
			require.Len(t, ts.RefreshCalls(), 1)
			assert.Equal(t, "at_old", ts.RefreshCalls()[0].Rejected)
		})
	}
}

func TestGateway_fakedesklet(t *testing.T) {
	var calls int
	s := fakedesklet.New(t, fakedesklet.Opts{MCP: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusOK)
	})})
	access, _ := s.IssueHostTokens()
	state := post(t, http.MethodPut, s.URL()+fakedesklet.HostPrefix+"/state", map[string]string{
		"Authorization": "Bearer " + access, "Content-Type": "application/json", SessionHeader: testSession,
	}, `{"name":"Mac","platform":"macos","os_version":"macOS 27.0","app_version":"1.0.0","protection":"none",
"max_runs":2,"runtimes":[],"folders":[]}`)
	require.Equal(t, http.StatusOK, state.status)

	active := s.StartRun(fakedesklet.StartRun{})
	ended := s.StartRun(fakedesklet.StartRun{})
	s.CancelRun(ended)

	ts := &mocks.TokenSourceMock{TokenFunc: func(context.Context) (string, error) { return access, nil }}
	g := startGateway(t, s.URL()+"/mcp", ts)

	assert.Equal(t, http.StatusOK, post(t, http.MethodPost, add(t, g, active, nil).MCP, nil, `{}`).status)
	assert.Equal(t, http.StatusConflict, post(t, http.MethodPost, add(t, g, ended, nil).MCP, nil, `{}`).status)
	assert.Equal(t, 1, calls)
	reqs := s.Requests()
	assert.Equal(t, ended, reqs[len(reqs)-1].Run)
}

func TestGateway_runIsolation(t *testing.T) {
	up := newUpstream(t, func(string) int { return http.StatusOK })
	g := startGateway(t, up.URL+"/mcp", tokens("at_new"))
	model := &Model{Vendor: testVendor(up.URL), Key: storedKey(KeyAPI)}
	a := add(t, g, "run_a", model)
	b := add(t, g, "run_b", model)
	require.NotEqual(t, a.Port, b.Port)

	onA := func(u string, port int) string { return portURL(a.Port) + strings.TrimPrefix(u, portURL(port)) }
	assert.Equal(t, http.StatusNotFound, post(t, http.MethodPost, onA(b.MCP, b.Port), nil, `{}`).status,
		"another run's MCP secret on this run's port")
	assert.Equal(t, http.StatusNotFound, post(t, http.MethodPost, onA(b.Model, b.Port)+"/v1/messages", nil, `{}`).status,
		"another run's model secret on this run's port")
	assert.Equal(t, http.StatusForbidden, post(t, http.MethodPost, a.MCP,
		map[string]string{"Host": "127.0.0.1:" + strconv.Itoa(b.Port)}, `{}`).status)
	assert.Empty(t, up.Calls())

	require.Equal(t, http.StatusOK, post(t, http.MethodPost, a.MCP, nil, `{}`).status)
	require.Equal(t, http.StatusOK, post(t, http.MethodPost, b.MCP, nil, `{}`).status)
	calls := up.Calls()
	require.Len(t, calls, 2)
	assert.Equal(t, "run_a", calls[0].header.Get(RunHeader))
	assert.Equal(t, "run_b", calls[1].header.Get(RunHeader))

	g.Remove("run_a")
	assertClosed(t, a.Port)
	assert.Equal(t, http.StatusOK, post(t, http.MethodPost, b.MCP, nil, `{}`).status)
}

type heldUpstream struct {
	*httptest.Server
	arrived atomic.Int32
	release func()
}

func newHeldUpstream(t *testing.T, holds func(*http.Request) bool) *heldUpstream {
	t.Helper()
	released := make(chan struct{})
	u := &heldUpstream{}
	var once sync.Once
	u.release = func() { once.Do(func() { close(released) }) }
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if holds(r) {
			u.arrived.Add(1)
			<-released
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(u.Close)
	t.Cleanup(u.release)
	return u
}

type answer struct {
	status     int
	retryAfter string
}

func fire(ctx context.Context, c *http.Client, u string, body io.Reader) answer {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, body)
	if err != nil {
		return answer{}
	}
	resp, err := c.Do(req)
	if err != nil {
		return answer{}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return answer{status: resp.StatusCode, retryAfter: resp.Header.Get("Retry-After")}
}

func flood(t *testing.T, c *http.Client, u string, n int) (chan answer, *sync.WaitGroup) {
	t.Helper()
	out := make(chan answer, n)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() { out <- fire(ctx, c, u, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)) })
	}
	return out, &wg
}

func floodClient(t *testing.T) *http.Client {
	t.Helper()
	tr := &http.Transport{MaxConnsPerHost: 64, MaxIdleConnsPerHost: 64}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

func TestGateway_limits(t *testing.T) {
	up := newHeldUpstream(t, func(r *http.Request) bool { return r.Header.Get(RunHeader) == "run_a" })
	host := rate.NewLimiter(25, 50)
	g := New(Opts{Endpoint: up.URL + "/mcp", Tokens: tokens("at_new"), Limiter: host})
	g.Start(t.Context())
	a, b := add(t, g, "run_a", nil), add(t, g, "run_b", nil)
	c := floodClient(t)

	held, heldWG := flood(t, c, a.MCP, 200)
	for range 200 - maxRunCalls {
		got := <-held
		require.Equal(t, answer{status: http.StatusTooManyRequests, retryAfter: "1"}, got)
	}
	require.Eventually(t, func() bool { return up.arrived.Load() == maxRunCalls }, time.Minute, 10*time.Millisecond)

	more, moreWG := flood(t, c, a.MCP, 300)
	moreWG.Wait()
	close(more)
	for got := range more {
		require.Equal(t, http.StatusTooManyRequests, got.status)
	}
	r := host.Reserve()
	assert.LessOrEqual(t, r.Delay(), maxLimiterWait, "a Host API call behind the flood")
	r.Cancel()

	assert.Equal(t, http.StatusOK, post(t, http.MethodPost, b.MCP, nil, `{}`).status, "another run during the flood")
	assert.Equal(t, int32(maxRunCalls), up.arrived.Load())

	up.release()
	heldWG.Wait()
	close(held)
	for got := range held {
		assert.Equal(t, http.StatusOK, got.status)
	}

	normal := add(t, g, "run_c", nil)
	for i := range runBurst + 2 {
		require.Equal(t, http.StatusOK, post(t, http.MethodPost, normal.MCP, nil, `{}`).status, "call %d", i)
	}
}

func TestGateway_limitsHostBusy(t *testing.T) {
	up := newUpstream(t, func(string) int { return http.StatusOK })
	host := rate.NewLimiter(rate.Every(time.Hour), 1)
	require.True(t, host.Allow())
	g := New(Opts{Endpoint: up.URL + "/mcp", Tokens: tokens("at_new"), Limiter: host})
	g.Start(t.Context())

	start := time.Now()
	resp := post(t, http.MethodPost, add(t, g, "run_1", nil).MCP, nil, `{}`)
	assert.Equal(t, http.StatusTooManyRequests, resp.status)
	assert.Equal(t, "1", resp.header.Get("Retry-After"))
	assert.Less(t, time.Since(start), maxLimiterWait, "a wait longer than the bound is refused at once")
	assert.Empty(t, up.Calls())
}

func TestGateway_limitsBodyUnread(t *testing.T) {
	up := newHeldUpstream(t, func(*http.Request) bool { return true })
	g := startGateway(t, up.URL+"/mcp", tokens("at_new"))
	u := add(t, g, "run_1", nil).MCP
	c := floodClient(t)

	_, heldWG := flood(t, c, u, maxRunCalls)
	require.Eventually(t, func() bool { return up.arrived.Load() == maxRunCalls }, time.Minute, 10*time.Millisecond)

	pr, pw := io.Pipe()
	defer pw.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	got := fire(ctx, c, u, pr)
	assert.Equal(t, answer{status: http.StatusTooManyRequests, retryAfter: "1"}, got)

	up.release()
	heldWG.Wait()
}
