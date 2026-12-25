package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/agentapi/mocks"
	"github.com/desklet-io/desklet/internal/httpx"
)

type waits struct {
	mu      sync.Mutex
	slept   []time.Duration
	notices []time.Duration
}

func (w *waits) sleep(ctx context.Context, d time.Duration) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.slept = append(w.slept, d)
	return ctx.Err()
}

func (w *waits) onWait(d time.Duration, _ string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.notices = append(w.notices, d)
}

func staticTokens() *mocks.TokenSourceMock {
	return &mocks.TokenSourceMock{
		TokenFunc:   func(context.Context) (string, error) { return "at1", nil },
		RefreshFunc: func(context.Context, string) (string, error) { return "at2", nil },
	}
}

func newTestClient(t *testing.T, tokens TokenSource, h http.HandlerFunc) (*Client, *waits) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	w := &waits{}
	c := New(Opts{BaseURL: srv.URL + "/api/agent/v1/", Tokens: tokens, OnWait: w.onWait})
	c.sleep = w.sleep
	return c, w
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func TestClient_do(t *testing.T) {
	t.Run("headers and query", func(t *testing.T) {
		c, _ := newTestClient(t, staticTokens(), func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodGet, r.Method)
			assert.Equal(t, "/api/agent/v1/desks", r.URL.Path)
			assert.Equal(t, "limit=5", r.URL.RawQuery)
			assert.Equal(t, "Bearer at1", r.Header.Get("Authorization"))
			assert.Equal(t, "application/json", r.Header.Get("Accept"))
			assert.Empty(t, r.Header.Get("Idempotency-Key"))
			writeJSON(w, http.StatusOK, `{"mode":"write","desks":[]}`)
		})
		var out DeskList
		require.NoError(t, c.do(t.Context(), http.MethodGet, "/desks", map[string][]string{"limit": {"5"}}, nil, &out))
		assert.Equal(t, DeskList{Mode: "write", Desks: []Desk{}}, out)
	})

	t.Run("post body and idempotency key", func(t *testing.T) {
		c, _ := newTestClient(t, staticTokens(), func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
			assert.Regexp(t, `^[0-9a-f]{32}$`, r.Header.Get("Idempotency-Key"))
			body, _ := io.ReadAll(r.Body)
			assert.JSONEq(t, `{"state":"idle"}`, string(body))
			writeJSON(w, http.StatusOK, `{}`)
		})
		require.NoError(t, c.do(t.Context(), http.MethodPost, "/status", nil, map[string]string{"state": "idle"}, nil))
	})

	t.Run("error body decoded", func(t *testing.T) {
		c, _ := newTestClient(t, staticTokens(), func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusForbidden,
				`{"message":"the file is larger than the 100 MiB limit","code":11,"limit":"file_size_bytes","max":104857600}`)
		})
		err := c.do(t.Context(), http.MethodPost, "/items", nil, struct{}{}, nil)
		var ae *APIError
		require.ErrorAs(t, err, &ae)
		assert.Equal(t, &APIError{Status: 403, Code: CodeLimitReached, Message: "the file is larger than the 100 MiB limit",
			Limit: "file_size_bytes", Max: 104857600}, ae)
		assert.Equal(t, "status 403: the file is larger than the 100 MiB limit", err.Error())
	})

	t.Run("html 502 after retries", func(t *testing.T) {
		var calls atomic.Int32
		c, w := newTestClient(t, staticTokens(), func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "  <html>"+strings.Repeat("x", 500)+"</html>")
		})
		err := c.do(t.Context(), http.MethodGet, "/desks", nil, nil, nil)
		var ae *APIError
		require.ErrorAs(t, err, &ae)
		assert.Equal(t, 502, ae.Status)
		assert.True(t, strings.HasPrefix(ae.Message, "Bad Gateway: <html>xxx"))
		assert.Len(t, ae.Message, len("Bad Gateway: ")+200+len("…"))
		assert.Equal(t, int32(3), calls.Load())
		assert.Equal(t, []time.Duration{time.Second, 2 * time.Second}, w.slept)
	})

	t.Run("401 refresh then retry", func(t *testing.T) {
		tokens := staticTokens()
		c, _ := newTestClient(t, tokens, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "Bearer at1" {
				writeJSON(w, http.StatusUnauthorized, `{"message":"invalid token","code":9}`)
				return
			}
			writeJSON(w, http.StatusOK, `{}`)
		})
		require.NoError(t, c.do(t.Context(), http.MethodGet, "/desks", nil, nil, nil))
		require.Len(t, tokens.RefreshCalls(), 1)
		assert.Equal(t, "at1", tokens.RefreshCalls()[0].Rejected)
	})

	t.Run("429 waits Retry-After", func(t *testing.T) {
		var calls atomic.Int32
		c, w := newTestClient(t, staticTokens(), func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) == 1 {
				w.Header().Set("Retry-After", "2")
				writeJSON(w, http.StatusTooManyRequests, `{"message":"rate limited","code":6}`)
				return
			}
			writeJSON(w, http.StatusOK, `{}`)
		})
		require.NoError(t, c.do(t.Context(), http.MethodGet, "/desks", nil, nil, nil))
		assert.Equal(t, []time.Duration{2 * time.Second}, w.slept)
		assert.Equal(t, []time.Duration{2 * time.Second}, w.notices)
	})

	t.Run("409 code 5 then 201 with the same key", func(t *testing.T) {
		var keys []string
		c, w := newTestClient(t, staticTokens(), func(w http.ResponseWriter, r *http.Request) {
			keys = append(keys, r.Header.Get("Idempotency-Key"))
			switch len(keys) {
			case 1:
				writeJSON(w, http.StatusServiceUnavailable, `{"message":"unavailable","code":0}`)
			case 2:
				w.Header().Set("Retry-After", "1")
				writeJSON(w, http.StatusConflict, `{"message":"request in progress","code":5}`)
			default:
				writeJSON(w, http.StatusCreated, `{"id":"itm_1"}`)
			}
		})
		var out Item
		require.NoError(t, c.do(t.Context(), http.MethodPost, "/items", nil, struct{}{}, &out))
		assert.Equal(t, "itm_1", out.ID)
		require.Len(t, keys, 3)
		assert.NotEmpty(t, keys[0])
		assert.Equal(t, keys[0], keys[1])
		assert.Equal(t, keys[0], keys[2])
		assert.Equal(t, []time.Duration{time.Second, time.Second}, w.slept)
	})

	t.Run("closed listener error has no path or query", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		addr := ln.Addr().String()
		require.NoError(t, ln.Close())
		w := &waits{}
		c := New(Opts{BaseURL: "http://" + addr + "/api/agent/v1", Tokens: staticTokens()})
		c.sleep = w.sleep
		err = c.do(t.Context(), http.MethodGet, "/items/itm_secret", map[string][]string{"sig": {"s3cr3t"}}, nil, nil)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "itm_secret")
		assert.NotContains(t, err.Error(), "s3cr3t")
		assert.NotContains(t, err.Error(), "/api")
		assert.Contains(t, err.Error(), addr)
		assert.Len(t, w.slept, 2)
	})

	t.Run("302 is returned, not followed", func(t *testing.T) {
		var followed atomic.Bool
		target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Store(true) }))
		t.Cleanup(target.Close)
		c, _ := newTestClient(t, staticTokens(), func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/bucket/key?X-Amz-Signature=abc", http.StatusFound)
		})
		err := c.do(t.Context(), http.MethodGet, "/items/itm_1/download", nil, nil, nil)
		var ae *APIError
		require.ErrorAs(t, err, &ae)
		assert.Equal(t, http.StatusFound, ae.Status)
		assert.False(t, followed.Load())
	})

	t.Run("cancel during retry wait", func(t *testing.T) {
		var calls atomic.Int32
		c, _ := newTestClient(t, staticTokens(), func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			writeJSON(w, http.StatusServiceUnavailable, `{"message":"unavailable","code":0}`)
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c.sleep = func(ctx context.Context, d time.Duration) error {
			cancel()
			return httpx.Sleep(ctx, d)
		}
		err := c.do(ctx, http.MethodGet, "/desks", nil, nil, nil)
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, int32(1), calls.Load())
	})
}

func TestRetryState_next(t *testing.T) {
	type step struct {
		wait   time.Duration
		notice string
		ok     bool
	}
	rate := &APIError{Status: http.StatusTooManyRequests}
	badGateway := &APIError{Status: http.StatusBadGateway}
	internal := &APIError{Status: http.StatusInternalServerError}
	conn := &transportError{err: errors.New("connection reset")}

	tests := []struct {
		name string
		opts callOpts
		errs []error
		want []step
	}{
		{name: "429 waits a second once, then is final", errs: []error{rate, rate},
			want: []step{{time.Second, "rate limited", true}, {}}},
		{name: "429 waits its retry-after",
			errs: []error{&APIError{Status: http.StatusTooManyRequests, RetryAfter: 5 * time.Second}},
			want: []step{{5 * time.Second, "rate limited", true}}},
		{name: "429 above the longest wait is final",
			errs: []error{&APIError{Status: http.StatusTooManyRequests, RetryAfter: maxRateWait + time.Second}},
			want: []step{{}}},
		{name: "502 backs off for three attempts", errs: []error{badGateway, badGateway, badGateway},
			want: []step{{time.Second, "", true}, {2 * time.Second, "", true}, {}}},
		{name: "409 code 5 waits its retry-after",
			errs: []error{&APIError{Status: http.StatusConflict, Code: CodeActionRejected, RetryAfter: 3 * time.Second}},
			want: []step{{3 * time.Second, "", true}}},
		{name: "409 of another code is final", errs: []error{&APIError{Status: http.StatusConflict, Code: 10}},
			want: []step{{}}},
		{name: "retryFor retries 5xx until the elapsed limit", opts: callOpts{retryFor: 10 * time.Second},
			errs: []error{internal, internal, internal, internal},
			want: []step{{time.Second, "", true}, {2 * time.Second, "", true}, {4 * time.Second, "", true}, {}}},
		{name: "500 without retryFor is final", errs: []error{internal}, want: []step{{}}},
		{name: "a later 500 backs off without retryFor",
			errs: []error{&APIError{Status: http.StatusInternalServerError, Retry: RetryLater}},
			want: []step{{time.Second, "", true}}},
		{name: "a no 409 code 5 is final",
			errs: []error{&APIError{Status: http.StatusConflict, Code: CodeActionRejected, Retry: RetryNo}},
			want: []step{{}}},
		{name: "a later 429 still waits only once", errs: []error{&APIError{Status: http.StatusTooManyRequests,
			Retry: RetryLater}, &APIError{Status: http.StatusTooManyRequests, Retry: RetryLater}},
			want: []step{{time.Second, "rate limited", true}, {}}},
		{name: "transport error retries", errs: []error{conn, conn, conn},
			want: []step{{time.Second, "", true}, {2 * time.Second, "", true}, {}}},
		{name: "401 is final once refreshed", errs: []error{&APIError{Status: http.StatusUnauthorized}}, want: []step{{}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := retryState{opts: tc.opts, start: time.Now()}
			got := make([]step, 0, len(tc.errs))
			for _, err := range tc.errs {
				wait, notice, ok := s.next(err)
				got = append(got, step{wait, notice, ok})
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestRetryState_refresh(t *testing.T) {
	s := retryState{}
	assert.False(t, s.refresh(&APIError{Status: http.StatusForbidden}))
	assert.True(t, s.refresh(&APIError{Status: http.StatusUnauthorized}))
	assert.False(t, s.refresh(&APIError{Status: http.StatusUnauthorized}), "a second 401 is final")
}

func TestSecureURL(t *testing.T) {
	tests := []struct {
		in   string
		want bool
	}{
		{in: "https://desklet.io/x", want: true},
		{in: "http://LocalHost/x", want: true},
		{in: "http://127.0.0.2/x", want: true},
		{in: "http://[::1]:8080/x", want: true},
		{in: "http://App.LocalHost:8080/x", want: true},
		{in: "http://desklet.io/x"},
		{in: "http://localhost.evil.com/x"},
		{in: "http://192.0.2.1/x"},
		{in: "ftp://desklet.io/x"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			u, err := url.Parse(tt.in)
			require.NoError(t, err)
			assert.Equal(t, tt.want, SecureURL(u))
		})
	}
}

type refuseHost struct {
	t    *testing.T
	host string
}

func (r refuseHost) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Hostname() == r.host {
		r.t.Errorf("a request was sent to %s", r.host)
		return nil, errors.New("refused")
	}
	return http.DefaultTransport.RoundTrip(req)
}

func TestModels(t *testing.T) {
	tests := []struct {
		name string
		v    any
		json string
	}{
		{name: "item", v: &Item{}, json: `{
			"id": "itm_1", "deskId": "dsk_1", "kind": "note",
			"title": "Today's handoff", "body": "- Review the landing page", "url": null,
			"file": null,
			"pinned": false, "color": "yellow",
			"author":   { "type": "device", "id": "dev_1", "name": "Chrome on macOS" },
			"editedBy": { "type": "device", "id": "dev_2", "name": "Safari on iPhone" },
			"editedAt": "2026-09-28T10:00:00Z",
			"versionOf": null, "version": 3, "uploadStatus": "ready",
			"doneAt": null, "inReplyTo": null,
			"createdAt": "2026-09-28T09:00:00Z", "updatedAt": "2026-09-28T10:00:00Z"
		}`},
		{name: "image item", v: &Item{}, json: `{
			"id": "itm_2", "deskId": "dsk_1", "kind": "image",
			"title": "screenshot.png", "body": "", "url": null,
			"file": { "size": 3072, "mime": "image/png", "width": 800, "height": 600, "thumb": true },
			"pinned": true, "color": "",
			"author":   { "type": "system", "id": null, "name": "Desklet" },
			"editedBy": null, "editedAt": null,
			"versionOf": "itm_1", "version": 1, "uploadStatus": "uploading",
			"doneAt": "2026-09-28T11:00:00Z", "inReplyTo": "itm_1",
			"createdAt": "2026-09-28T09:00:00Z", "updatedAt": "2026-09-28T10:00:00Z"
		}`},
		{name: "desk list", v: &DeskList{}, json: `{"mode": "write", "desks": [
			{ "id": "dsk_1", "name": "Inbox", "position": 0, "inbox": true, "openCount": 3,
			  "createdAt": "2026-09-28T09:00:00Z", "updatedAt": "2026-09-28T10:00:00Z" },
			{ "id": "dsk_2", "name": "My desk", "position": 1, "inbox": false, "openCount": null,
			  "createdAt": "2026-09-28T09:00:00Z", "updatedAt": "2026-09-28T10:00:00Z" }
		]}`},
		{name: "item page", v: &ItemPage{}, json: `{"items": [], "nextCursor": null}`},
		{name: "status", v: &Status{}, json: `{ "state": "working", "text": "Reviewing the screenshot",
			"itemId": "itm_2", "taskId": "tsk_1", "at": "2026-09-28T10:00:00Z" }`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, json.Unmarshal([]byte(tc.json), tc.v))
			out, err := json.Marshal(tc.v)
			require.NoError(t, err)
			assert.JSONEq(t, tc.json, string(out))
		})
	}
}
