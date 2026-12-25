package oauth

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/httpx"
)

type recorder struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (r *recorder) wait(ctx context.Context, d time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.waits = append(r.waits, d)
	return ctx.Err()
}

func newTestClient(t *testing.T, h http.HandlerFunc) (*Client, *recorder) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	rec := &recorder{}
	return New(Opts{BaseURL: srv.URL + "/", HTTP: srv.Client(), Wait: rec.wait}), rec
}

func parseForm(t *testing.T, r *http.Request) {
	t.Helper()
	assert.Equal(t, http.MethodPost, r.Method)
	assert.Equal(t, "application/x-www-form-urlencoded", r.Header.Get("Content-Type"))
	assert.NoError(t, r.ParseForm())
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func oauthError(code, desc string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		writeJSON(w, http.StatusBadRequest, `{"error":"`+code+`","error_description":"`+desc+`"}`)
	}
}

func tokenOK(w http.ResponseWriter) {
	writeJSON(w, http.StatusOK, `{"access_token":"at","refresh_token":"rt","token_type":"Bearer","expires_in":3600}`)
}

func TestClient_DeviceAuthorize(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			parseForm(t, r)
			assert.Equal(t, "/oauth/device_authorization", r.URL.Path)
			assert.Equal(t, "desklet-cli", r.PostForm.Get("client_id"))
			assert.NotContains(t, r.PostForm, "scope")
			writeJSON(w, http.StatusOK, `{"device_code":"dc","user_code":"ABCD-EFGH",
				"verification_uri":"http://localhost/connect","verification_uri_complete":"http://localhost/connect?code=ABCD-EFGH",
				"expires_in":600,"interval":5}`)
		})
		dc, err := c.DeviceAuthorize(t.Context(), "", "")
		require.NoError(t, err)
		assert.Equal(t, DeviceCode{
			DeviceCode:              "dc",
			UserCode:                "ABCD-EFGH",
			VerificationURI:         "http://localhost/connect",
			VerificationURIComplete: "http://localhost/connect?code=ABCD-EFGH",
			ExpiresIn:               600,
			Interval:                5,
		}, dc)
	})
	t.Run("host scope", func(t *testing.T) {
		c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			parseForm(t, r)
			assert.Equal(t, "host", r.PostForm.Get("scope"))
			writeJSON(w, http.StatusOK, `{"device_code":"dc","user_code":"ABCD-EFGH","expires_in":600,"interval":5}`)
		})
		_, err := c.DeviceAuthorize(t.Context(), "host", "")
		require.NoError(t, err)
	})
	t.Run("rate limited", func(t *testing.T) {
		c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, "Too Many Requests\n")
		})
		_, err := c.DeviceAuthorize(t.Context(), "", "")
		var oe *Error
		require.ErrorAs(t, err, &oe)
		assert.Equal(t, &Error{Status: 429, Description: "Too Many Requests", RetryAfter: 30 * time.Second}, oe)
		assert.Equal(t, "device authorization: status 429: Too Many Requests", err.Error())
	})
}

func TestClient_PollToken(t *testing.T) {
	closeConn := func(w http.ResponseWriter) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}
	unavailable := func(w http.ResponseWriter) {
		w.Header().Set("Retry-After", "7")
		writeJSON(w, http.StatusServiceUnavailable, `{"message":"unavailable","code":0}`)
	}
	pending := oauthError("authorization_pending", "")

	tbl := []struct {
		name      string
		interval  int
		expiresIn int
		steps     []func(w http.ResponseWriter)
		wantErr   error
		wantMsg   string
		wantWaits []time.Duration
		wantCalls int
	}{
		{name: "pending twice then token", interval: 5, steps: []func(http.ResponseWriter){pending, pending, tokenOK},
			wantWaits: []time.Duration{5 * time.Second, 5 * time.Second, 5 * time.Second}},
		{name: "zero interval defaults to 5s", steps: []func(http.ResponseWriter){tokenOK},
			wantWaits: []time.Duration{5 * time.Second}},
		{name: "slow_down raises the interval", interval: 5,
			steps:     []func(http.ResponseWriter){oauthError("slow_down", ""), pending, tokenOK},
			wantWaits: []time.Duration{5 * time.Second, 10 * time.Second, 10 * time.Second}},
		{name: "503 and a closed connection keep polling", interval: 5,
			steps:     []func(http.ResponseWriter){unavailable, closeConn, tokenOK},
			wantWaits: []time.Duration{5 * time.Second, 7 * time.Second, 5 * time.Second}},
		{name: "expired_token", interval: 5, steps: []func(http.ResponseWriter){oauthError("expired_token", "")},
			wantErr: ErrExpired},
		{name: "access_denied", interval: 5,
			steps:   []func(http.ResponseWriter){oauthError("access_denied", "connection limit reached")},
			wantErr: ErrDenied, wantMsg: "poll token: access_denied: connection limit reached"},
		{name: "undecodable token response stops polling", interval: 5,
			steps:   []func(http.ResponseWriter){func(w http.ResponseWriter) { writeJSON(w, http.StatusOK, `{"access_token":`) }},
			wantMsg: "poll token: decode response: unexpected EOF", wantCalls: 1},
		{name: "deadline passes", interval: 5, expiresIn: 12,
			steps:   []func(http.ResponseWriter){pending, pending, pending, pending},
			wantErr: ErrExpired, wantCalls: 2},
		{name: "Retry-After past the expiry", interval: 5, expiresIn: 600,
			steps: []func(http.ResponseWriter){func(w http.ResponseWriter) {
				w.Header().Set("Retry-After", "3600")
				writeJSON(w, http.StatusServiceUnavailable, `{}`)
			}},
			wantErr: ErrExpired, wantCalls: 1, wantWaits: []time.Duration{5 * time.Second}},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			calls := 0
			c, rec := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				parseForm(t, r)
				assert.Equal(t, "/oauth/token", r.URL.Path)
				assert.Equal(t, "urn:ietf:params:oauth:grant-type:device_code", r.PostForm.Get("grant_type"))
				assert.Equal(t, "dc", r.PostForm.Get("device_code"))
				assert.Equal(t, "desklet-cli", r.PostForm.Get("client_id"))
				mu.Lock()
				step := tt.steps[min(calls, len(tt.steps)-1)]
				calls++
				mu.Unlock()
				step(w)
			})

			tok, err := c.PollToken(t.Context(), DeviceCode{DeviceCode: "dc", Interval: tt.interval, ExpiresIn: tt.expiresIn})
			if tt.wantErr != nil || tt.wantMsg != "" {
				require.Error(t, err)
				if tt.wantErr != nil {
					require.ErrorIs(t, err, tt.wantErr)
				}
				if tt.wantMsg != "" {
					assert.Equal(t, tt.wantMsg, err.Error())
				}
				if tt.wantCalls > 0 {
					assert.Equal(t, tt.wantCalls, calls)
				}
				if tt.wantWaits != nil {
					assert.Equal(t, tt.wantWaits, rec.waits)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, Token{AccessToken: "at", RefreshToken: "rt", TokenType: "Bearer", ExpiresIn: 3600}, tok)
			assert.Equal(t, tt.wantWaits, rec.waits)
			assert.Equal(t, len(tt.steps), calls)
		})
	}

	t.Run("context canceled mid-wait", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { pending(w) }))
		t.Cleanup(srv.Close)
		ctx, cancel := context.WithCancel(t.Context())
		waits := 0
		c := New(Opts{BaseURL: srv.URL, HTTP: srv.Client(), Wait: func(ctx context.Context, d time.Duration) error {
			waits++
			if waits == 1 {
				return nil
			}
			cancel()
			return httpx.Sleep(ctx, d)
		}})
		_, err := c.PollToken(ctx, DeviceCode{DeviceCode: "dc", Interval: 0, ExpiresIn: 600})
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, 2, waits)
	})
}

func TestClient_Refresh(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			parseForm(t, r)
			assert.Equal(t, "/oauth/token", r.URL.Path)
			assert.Equal(t, "refresh_token", r.PostForm.Get("grant_type"))
			assert.Equal(t, "old-rt", r.PostForm.Get("refresh_token"))
			assert.Equal(t, "desklet-cli", r.PostForm.Get("client_id"))
			writeJSON(w, http.StatusOK, `{"access_token":"at","refresh_token":"rt","token_type":"Bearer","expires_in":3600,
				"scope":"host"}`)
		})
		tok, err := c.Refresh(t.Context(), "old-rt")
		require.NoError(t, err)
		assert.Equal(t, Token{AccessToken: "at", RefreshToken: "rt", TokenType: "Bearer", ExpiresIn: 3600, Scope: "host"}, tok)
	})
	t.Run("invalid_grant", func(t *testing.T) {
		c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
			oauthError("invalid_grant", "refresh token revoked")(w)
		})
		_, err := c.Refresh(t.Context(), "old-rt")
		require.ErrorIs(t, err, ErrInvalidGrant)
		require.NotErrorIs(t, err, ErrDenied)
	})
	t.Run("server error is not invalid_grant", func(t *testing.T) {
		c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		})
		_, err := c.Refresh(t.Context(), "old-rt")
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrInvalidGrant)
	})
}

func TestClient_Refresh_noRedirect(t *testing.T) {
	var hits atomic.Int32
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		tokenOK(w)
	}))
	t.Cleanup(b.Close)
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, b.URL+"/oauth/token", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(a.Close)

	_, err := New(Opts{BaseURL: a.URL}).Refresh(t.Context(), "old-rt")

	var oe *Error
	require.ErrorAs(t, err, &oe)
	assert.Equal(t, http.StatusTemporaryRedirect, oe.Status)
	assert.Zero(t, hits.Load())
}

func TestClient_stalled(t *testing.T) {
	c, _ := newTestClient(t, func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	})
	c.callTimeout = 50 * time.Millisecond

	_, err := c.Refresh(t.Context(), "rt")
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestClient_Revoke(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			parseForm(t, r)
			assert.Equal(t, "/oauth/revoke", r.URL.Path)
			assert.Equal(t, "rt", r.PostForm.Get("token"))
			assert.Equal(t, "refresh_token", r.PostForm.Get("token_type_hint"))
			assert.Equal(t, "desklet-cli", r.PostForm.Get("client_id"))
			w.WriteHeader(http.StatusOK)
		})
		require.NoError(t, c.Revoke(t.Context(), "rt"))
	})
}
