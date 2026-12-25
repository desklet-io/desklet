package gateway

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testVendor(upstream string) Vendor {
	return Vendor{
		Upstream:   upstream,
		KeyHeaders: map[KeyKind]string{KeyAPI: "x-api-key", KeyOAuth: "Authorization"},
		Routes: []Route{
			{Method: http.MethodPost, Path: "/v1/messages"},
			{Method: http.MethodPost, Path: "/v1beta/models/*:countTokens"},
		},
	}
}

func storedKey(kind KeyKind) func(context.Context, string) (Key, error) {
	return func(context.Context, string) (Key, error) { return Key{Kind: kind, Value: "sk-real"}, nil }
}

func TestGateway_modelKey(t *testing.T) {
	tests := []struct {
		name   string
		kind   KeyKind
		header string
		want   string
	}{
		{name: "an API key", kind: KeyAPI, header: "X-Api-Key", want: "sk-real"},
		{name: "an OAuth token", kind: KeyOAuth, header: "Authorization", want: "Bearer sk-real"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			up := newUpstream(t, func(string) int { return http.StatusOK })
			g := startGateway(t, up.URL, tokens("at_new"))
			urls := add(t, g, "run_1", &Model{Vendor: testVendor(up.URL + "/base"), Key: storedKey(tt.kind)})

			resp := post(t, http.MethodPost, urls.Model+"/v1/messages?beta=true", map[string]string{
				"X-Api-Key":         "desklet",
				"Authorization":     "Bearer desklet",
				"X-Goog-Api-Key":    "desklet",
				"Anthropic-Version": "2023-06-01",
				"X-Stainless-Os":    "MacOS",
				"Anthropic-Dangerous-Direct-Browser-Access": "true",
				"Cookie": "x=y",
			}, `{"model":"m"}`)

			require.Equal(t, http.StatusOK, resp.status)
			assert.Empty(t, resp.header.Get("Set-Cookie"))
			calls := up.Calls()
			require.Len(t, calls, 1)
			h := calls[0].header
			assert.Equal(t, tt.want, h.Get(tt.header))
			for _, k := range []string{"X-Api-Key", "Authorization", "X-Goog-Api-Key"} {
				if k != tt.header {
					assert.Empty(t, h.Get(k), k)
				}
			}
			assert.Equal(t, "2023-06-01", h.Get("Anthropic-Version"))
			assert.Equal(t, "MacOS", h.Get("X-Stainless-Os"))
			assert.Empty(t, h.Get("Anthropic-Dangerous-Direct-Browser-Access"))
			assert.Empty(t, h.Get("Cookie"))
			assert.Empty(t, h.Get(RunHeader))
			assert.Equal(t, `{"model":"m"}`, calls[0].body)
		})
	}
}

func TestGateway_modelRefusals(t *testing.T) {
	up := newUpstream(t, func(string) int { return http.StatusOK })
	g := startGateway(t, up.URL, tokens("at_new"))
	model := &Model{Vendor: testVendor(up.URL), Key: storedKey(KeyAPI)}
	first := add(t, g, "run_1", model)
	live, base := first.Model, portURL(first.Port)
	noKey := add(t, g, "run_3", &Model{Vendor: testVendor(up.URL), Key: func(context.Context, string) (Key, error) {
		return Key{}, errors.New("no key")
	}}).Model
	mcpOnly := strings.Replace(add(t, g, "run_4", nil).MCP, mcpPrefix, modelPrefix, 1)

	tests := []struct {
		name, method, url string
		hdr               map[string]string
		status            int
	}{
		{name: "a path outside the allowlist", method: http.MethodPost, url: live + "/v1/files", status: http.StatusNotFound},
		{name: "a wrong method", method: http.MethodGet, url: live + "/v1/messages", status: http.StatusNotFound},
		{name: "a climbing path", method: http.MethodPost, url: live + "/v1/x/../messages", status: http.StatusNotFound},
		{name: "an encoded slash", method: http.MethodPost, url: live + "/v1%2Fmessages", status: http.StatusNotFound},
		{name: "a wildcard over segments", method: http.MethodPost, url: live + "/v1beta/models/a/b:countTokens",
			status: http.StatusNotFound},
		{name: "an unknown secret", method: http.MethodPost, url: base + modelPrefix + "nope/v1/messages",
			status: http.StatusNotFound},
		{name: "a run without a model", method: http.MethodPost, url: mcpOnly + "/v1/messages",
			status: http.StatusNotFound},
		{name: "no stored key", method: http.MethodPost, url: noKey + "/v1/messages",
			status: http.StatusServiceUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.status, post(t, tt.method, tt.url, tt.hdr, `{}`).status)
		})
	}
	assert.Empty(t, up.Calls())

	resp := post(t, http.MethodPost, live+"/v1beta/models/gemini-2:countTokens", nil, `{}`)
	assert.Equal(t, http.StatusOK, resp.status)
}

func TestGateway_modelPerRun(t *testing.T) {
	up := newUpstream(t, func(string) int { return http.StatusOK })
	g := startGateway(t, up.URL, tokens("at_new"))
	model := func(home string) *Model {
		return &Model{Vendor: testVendor(up.URL), Key: storedKey(KeyAPI), Home: home}
	}

	first := add(t, g, "run_1", model("/homes/a"))
	second := add(t, g, "run_2", model("/homes/b"))
	assert.NotEqual(t, first.Port, second.Port)
	assert.NotEqual(t, first.Model, second.Model)

	_, err := g.Add("run_3", model("/homes/a"))
	require.ErrorIs(t, err, errHomeInUse, "a home holds one model URL, so two live runs must not share it")

	g.Remove("run_1")
	assertClosed(t, first.Port)
	assert.Equal(t, http.StatusOK, post(t, http.MethodPost, second.Model+"/v1/messages", nil, `{}`).status)
	add(t, g, "run_3", model("/homes/a"))
}

func assertClosed(t *testing.T, port int) {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err == nil {
		_ = conn.Close()
	}
	assert.Error(t, err, "a removed run's port refuses connections")
}

func TestGateway_modelStream(t *testing.T) {
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: one\n\n"))
		w.(http.Flusher).Flush()
		<-release
		_, _ = w.Write([]byte("data: two\n\n"))
	}))
	t.Cleanup(up.Close)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	g := startGateway(t, up.URL, tokens("at_new"))
	u := add(t, g, "run_1", &Model{Vendor: testVendor(up.URL), Key: storedKey(KeyAPI)}).Model

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, u+"/v1/messages", http.NoBody)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))

	rd := bufio.NewReader(resp.Body)
	line, err := rd.ReadString('\n')
	require.NoError(t, err)
	assert.Equal(t, "data: one\n", line)

	close(release)
	_, _ = rd.ReadString('\n')
	line, err = rd.ReadString('\n')
	require.NoError(t, err)
	assert.Equal(t, "data: two\n", line)
}

func TestGateway_addUnix(t *testing.T) {
	up := newUpstream(t, func(string) int { return http.StatusOK })
	g := startGateway(t, up.URL, tokens("at_new"))
	dir, err := os.MkdirTemp("", "gw")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "gateway.sock")

	urls, err := g.AddUnix("run_1", sock, &Model{Vendor: testVendor(up.URL), Key: storedKey(KeyAPI)})
	require.NoError(t, err)
	other := add(t, g, "run_2", &Model{Vendor: testVendor(up.URL), Key: storedKey(KeyAPI)})
	assert.Equal(t, BridgePort, urls.Port)
	assert.Equal(t, "unix", g.runs["run_1"].srv.ln.Addr().Network(), "a socket run opens no TCP port")
	assert.Equal(t, "tcp", g.runs["run_2"].srv.ln.Addr().Network(), "a TCP run still listens on loopback")
	host := strings.TrimPrefix(portURL(BridgePort), "http://")

	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	call := func(u string) (int, error) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, u, http.NoBody)
		require.NoError(t, err)
		resp, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		_ = resp.Body.Close()
		return resp.StatusCode, nil
	}

	status, err := call(urls.Model + "/v1/messages")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, status)
	status, err = call(urls.MCP)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, "sk-real", up.Calls()[0].header.Get("X-Api-Key"))

	status, err = call(strings.Replace(urls.MCP, host, "127.0.0.1:"+strconv.Itoa(other.Port), 1))
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, status, "the socket answers only the bridge port's Host")
	assert.Len(t, up.Calls(), 2)

	g.Remove("run_1")
	client.CloseIdleConnections()
	_, err = call(urls.Model + "/v1/messages")
	assert.Error(t, err)
}

func TestGateway_modelLimits(t *testing.T) {
	up := newHeldUpstream(t, func(r *http.Request) bool { return r.URL.Path == "/v1/messages" })
	g := startGateway(t, up.URL+"/mcp", tokens("at_new"))
	urls := add(t, g, "run_1", &Model{Vendor: testVendor(up.URL), Key: storedKey(KeyAPI)})
	c := floodClient(t)

	_, heldWG := flood(t, c, urls.Model+"/v1/messages", maxModelCalls)
	require.Eventually(t, func() bool { return up.arrived.Load() == maxModelCalls }, time.Minute,
		10*time.Millisecond)

	resp := post(t, http.MethodPost, urls.Model+"/v1/messages", nil, `{}`)
	assert.Equal(t, http.StatusTooManyRequests, resp.status)
	assert.Equal(t, "1", resp.header.Get("Retry-After"))
	assert.Equal(t, http.StatusOK, post(t, http.MethodPost, urls.MCP, nil, `{}`).status, "model streams take no MCP slot")

	up.release()
	heldWG.Wait()
}

func TestGateway_modelNoCredits(t *testing.T) {
	const empty = `{"error":{"type": "insufficient_quota"}}`
	var paid atomic.Bool
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if paid.Load() {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("X-Ratelimit-Reset-Requests", "1h")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(empty))
	}))
	t.Cleanup(up.Close)
	g := startGateway(t, up.URL, tokens("at_new"))
	v := testVendor(up.URL)
	v.Credits.Empty = `"insufficient_quota"`
	urls := add(t, g, "run_1", &Model{Vendor: v, Key: storedKey(KeyAPI)})

	resp := post(t, http.MethodPost, urls.Model+"/v1/messages", nil, `{}`)
	assert.Equal(t, http.StatusTooManyRequests, resp.status)
	assert.Equal(t, empty, resp.body, "the runtime still reads the vendor's own answer")
	assert.True(t, g.NoCredits("run_1"))
	_, limited := g.Limited("run_1")
	assert.False(t, limited, "an empty account has no reset time, so it is not a usage limit")

	paid.Store(true)
	assert.Equal(t, http.StatusOK, post(t, http.MethodPost, urls.Model+"/v1/messages", nil, `{}`).status)
	assert.False(t, g.NoCredits("run_1"), "a later answer means credits were added")
}

func TestGateway_modelUsageLimit(t *testing.T) {
	reset := time.Now().Add(3 * time.Hour).Truncate(time.Second)
	tests := []struct {
		name      string
		header    map[string]string
		wantReset time.Time
	}{
		{"a subscription limit gives its reset", map[string]string{
			"Anthropic-Ratelimit-Unified-Reset": strconv.FormatInt(reset.Unix(), 10)}, reset},
		{"the latest of the windows wins", map[string]string{"X-Codex-Primary-Reset-After-Seconds": "60",
			"X-Codex-Secondary-Reset-After-Seconds": "10800"}, reset},
		{"a spent short window does not wait for the weekly reset", map[string]string{
			"X-Codex-Primary-Used-Percent": "100", "X-Codex-Primary-Reset-After-Seconds": "10800",
			"X-Codex-Secondary-Used-Percent": "40", "X-Codex-Secondary-Reset-After-Seconds": "500000"}, reset},
		{"a throttle with no spent window waits only for Retry-After", map[string]string{"Retry-After": "10800",
			"X-Codex-Primary-Used-Percent": "20", "X-Codex-Primary-Reset-After-Seconds": "60",
			"X-Codex-Secondary-Used-Percent": "40", "X-Codex-Secondary-Reset-After-Seconds": "500000"}, reset},
		{"an HTTP date in Retry-After", map[string]string{"Retry-After": reset.UTC().Format(http.TimeFormat)}, reset},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			limited := true
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if !limited {
					w.WriteHeader(http.StatusOK)
					return
				}
				for k, v := range tt.header {
					w.Header().Set(k, v)
				}
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			t.Cleanup(up.Close)
			g := startGateway(t, up.URL, tokens("at_new"))
			urls := add(t, g, "run_1", &Model{Vendor: testVendor(up.URL), Key: storedKey(KeyAPI)})

			assert.Equal(t, http.StatusTooManyRequests, post(t, http.MethodPost, urls.Model+"/v1/messages", nil, `{}`).status)
			at, ok := g.Limited("run_1")
			require.True(t, ok)
			assert.WithinDuration(t, tt.wantReset, at, 2*time.Second)

			limited = false
			assert.Equal(t, http.StatusOK, post(t, http.MethodPost, urls.Model+"/v1/messages", nil, `{}`).status)
			_, ok = g.Limited("run_1")
			assert.False(t, ok, "a later answer means the runtime got past the limit")
		})
	}
}

func chatGPTVendor(upstream string) Vendor {
	return Vendor{
		Upstream:   upstream,
		KeyHeaders: map[KeyKind]string{KeyChatGPT: "Authorization"},
		Routes: []Route{
			{Method: http.MethodPost, Path: "/backend-api/codex/responses"},
			{Method: http.MethodGet, Path: "/backend-api/codex/models"},
		},
		NotIncluded: "usage_not_included",
	}
}

type signIn struct {
	mu       sync.Mutex
	rejected []string
	refuse   bool
	token    string
}

func (s *signIn) key(_ context.Context, rejected string) (Key, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rejected != "" {
		s.rejected = append(s.rejected, rejected)
	}
	if s.refuse {
		return Key{}, ErrSignInRefused
	}
	return Key{Kind: KeyChatGPT, Value: s.token, Account: "acct_1"}, nil
}

func TestGateway_modelChatGPT(t *testing.T) {
	var answer atomic.Value
	var calls atomic.Int32
	var got atomic.Value
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		got.Store(r.Header.Clone())
		a := answer.Load().(func(w http.ResponseWriter))
		a(w)
	}))
	t.Cleanup(up.Close)
	ok := func(w http.ResponseWriter) {
		w.Header().Set("X-Codex-Turn-State", "sticky")
		w.WriteHeader(http.StatusOK)
	}

	t.Run("the call carries the sign-in, never the dummy key", func(t *testing.T) {
		answer.Store(ok)
		g := startGateway(t, up.URL, tokens("at_new"))
		u := add(t, g, "run_1", &Model{Vendor: chatGPTVendor(up.URL), Key: (&signIn{token: "at_real"}).key}).Model

		resp := post(t, http.MethodPost, u+"/backend-api/codex/responses", map[string]string{
			"Authorization": "Bearer desklet", "X-Codex-Turn-State": "sticky"}, `{}`)

		require.Equal(t, http.StatusOK, resp.status)
		h := got.Load().(http.Header)
		assert.Equal(t, []string{"Bearer at_real"}, h.Values("Authorization"))
		assert.Equal(t, "acct_1", h.Get("ChatGPT-Account-Id"))
		assert.Equal(t, "sticky", h.Get("X-Codex-Turn-State"))
		assert.Equal(t, "sticky", resp.header.Get("X-Codex-Turn-State"), "Codex echoes it on the next call of the turn")

		assert.Equal(t, http.StatusOK, post(t, http.MethodGet, u+"/backend-api/codex/models", nil, "").status)
		for _, p := range []string{"/backend-api/codex/responses/compact", "/backend-api/conversation", "/v1/responses"} {
			assert.Equal(t, http.StatusNotFound, post(t, http.MethodPost, u+p, nil, `{}`).status, p)
		}
	})

	t.Run("a rejected token is refreshed once and the 401 goes back to the runtime", func(t *testing.T) {
		answer.Store(func(w http.ResponseWriter) { w.WriteHeader(http.StatusUnauthorized) })
		g := startGateway(t, up.URL, tokens("at_new"))
		s := &signIn{token: "at_stale"}
		u := add(t, g, "run_1", &Model{Vendor: chatGPTVendor(up.URL), Key: s.key}).Model
		before := calls.Load()

		assert.Equal(t, http.StatusUnauthorized, post(t, http.MethodPost, u+"/backend-api/codex/responses", nil, `{}`).status)
		assert.Equal(t, []string{"at_stale"}, s.rejected)
		assert.Equal(t, before+1, calls.Load(), "nothing is replayed")
		assert.False(t, g.SignInRefused("run_1"))
	})

	t.Run("a refused sign-in answers 401, never 503, and is noted", func(t *testing.T) {
		answer.Store(func(w http.ResponseWriter) { w.WriteHeader(http.StatusUnauthorized) })
		g := startGateway(t, up.URL, tokens("at_new"))
		u := add(t, g, "run_1", &Model{Vendor: chatGPTVendor(up.URL), Key: (&signIn{refuse: true}).key}).Model
		before := calls.Load()
		assert.Equal(t, http.StatusUnauthorized, post(t, http.MethodPost, u+"/backend-api/codex/responses", nil, `{}`).status)
		assert.Equal(t, before, calls.Load(), "no call leaves without a token")
		assert.True(t, g.SignInRefused("run_1"))
	})

	t.Run("a refresh refused after a 401 is noted", func(t *testing.T) {
		answer.Store(func(w http.ResponseWriter) { w.WriteHeader(http.StatusUnauthorized) })
		g := startGateway(t, up.URL, tokens("at_new"))
		s := &signIn{token: "at_revoked"}
		key := func(ctx context.Context, rejected string) (Key, error) {
			if rejected != "" {
				return Key{}, ErrSignInRefused
			}
			return s.key(ctx, "")
		}
		u := add(t, g, "run_1", &Model{Vendor: chatGPTVendor(up.URL), Key: key}).Model

		assert.Equal(t, http.StatusUnauthorized, post(t, http.MethodPost, u+"/backend-api/codex/responses", nil, `{}`).status)
		assert.True(t, g.SignInRefused("run_1"))
	})

	t.Run("a plan without Codex is not a usage limit", func(t *testing.T) {
		const body = `{"error":{"code":"usage_not_included"}}`
		answer.Store(func(w http.ResponseWriter) {
			w.Header().Set("X-Codex-Primary-Reset-After-Seconds", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(body))
		})
		g := startGateway(t, up.URL, tokens("at_new"))
		u := add(t, g, "run_1", &Model{Vendor: chatGPTVendor(up.URL), Key: (&signIn{token: "at_real"}).key}).Model

		resp := post(t, http.MethodPost, u+"/backend-api/codex/responses", nil, `{}`)
		assert.Equal(t, http.StatusTooManyRequests, resp.status)
		assert.Equal(t, body, resp.body)
		assert.True(t, g.NotIncluded("run_1"))
		_, limited := g.Limited("run_1")
		assert.False(t, limited)

		answer.Store(func(w http.ResponseWriter) {
			w.Header().Set("X-Codex-Primary-Reset-After-Seconds", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"usage_limit_reached"}}`))
		})
		assert.Equal(t, http.StatusTooManyRequests, post(t, http.MethodPost, u+"/backend-api/codex/responses", nil, `{}`).status)
		assert.False(t, g.NotIncluded("run_1"))
		_, limited = g.Limited("run_1")
		assert.True(t, limited, "a spent plan waits for its reset")
	})
}
