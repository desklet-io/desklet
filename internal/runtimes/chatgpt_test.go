package runtimes

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/hoststate"
)

var chatGPTNow = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func TestChatGPTSource_Refresh(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		expiresIn time.Duration
		rejected  bool
		status    int
		want      int
		wantErr   error
		calls     int32
	}{
		{name: "fresh token kept", expiresIn: 5 * 24 * time.Hour, want: 1},
		{name: "near expiry refreshed", expiresIn: time.Hour, status: http.StatusOK, want: 2, calls: 1},
		{name: "rejected token refreshed", expiresIn: 5 * 24 * time.Hour, rejected: true, status: http.StatusOK,
			want: 2, calls: 1},
		{name: "vendor down keeps a valid token", expiresIn: time.Hour, status: http.StatusBadGateway, want: 1,
			calls: 1},
		{name: "vendor down with the rejected token", expiresIn: time.Hour, rejected: true,
			status: http.StatusBadGateway, calls: 1},
		{name: "refused", expiresIn: time.Hour, status: http.StatusUnauthorized, wantErr: ErrSignInRefused, calls: 1},
		{name: "a challenge page keeps a valid token", expiresIn: time.Hour, status: http.StatusForbidden, want: 1,
			calls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			s, dir := newChatGPTSource(t, func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(tt.status)
				_, _ = w.Write(refreshAnswer(2))
			})
			writeAuth(t, dir, 1, chatGPTNow.Add(tt.expiresIn))
			rejected := ""
			if tt.rejected {
				rejected = accessToken(1, chatGPTNow.Add(tt.expiresIn))
			}

			got, err := s.Refresh(t.Context(), rejected)
			assert.Equal(t, tt.calls, calls.Load())
			if tt.want == 0 {
				require.Error(t, err)
				if tt.wantErr != nil {
					assert.ErrorIs(t, err, tt.wantErr)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, tokenNumber(t, got.AccessToken))
			assert.Equal(t, "acc", got.AccountID)
			assert.Equal(t, "plus", got.Tier)

			saved, _, err := dir.LoadChatGPT("codex")
			require.NoError(t, err)
			assert.Equal(t, tt.want, tokenNumber(t, saved.AccessToken))
		})
	}
}

func TestChatGPTSource_Refresh_lockHeld(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	s, dir := newChatGPTSource(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write(refreshAnswer(2))
	})
	writeAuth(t, dir, 1, chatGPTNow.Add(time.Hour))

	unlock, err := dir.LockChatGPT(t.Context(), "codex")
	require.NoError(t, err)
	defer unlock()

	start := time.Now()
	got, err := s.Token(t.Context())
	require.NoError(t, err, "a sign-in in progress must not fail calls while the stored token still works")
	assert.Less(t, time.Since(start), time.Second, "a sign-in in progress must not stall calls")
	assert.Equal(t, 1, tokenNumber(t, got.AccessToken))
	assert.Zero(t, calls.Load(), "a login holding the lock is never raced by a refresh")
}

func TestChatGPTSource_Refresh_refusedStays(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	status := http.StatusUnauthorized
	s, dir := newChatGPTSource(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(status)
		_, _ = w.Write(refreshAnswer(3))
	})
	writeAuth(t, dir, 1, chatGPTNow.Add(time.Hour))

	_, err := s.Token(t.Context())
	require.ErrorIs(t, err, ErrSignInRefused)
	_, err = s.Token(t.Context())
	require.ErrorIs(t, err, ErrSignInRefused)
	assert.Equal(t, int32(1), calls.Load(), "a refused sign-in is not retried")
	assert.FileExists(t, dir.RuntimesChanged(), "a refusal is reported at once")

	restarted := NewChatGPTSource(s.opts)
	require.ErrorIs(t, restarted.Check(), ErrSignInRefused, "a restart does not forget the refusal")
	_, err = restarted.Token(t.Context())
	require.ErrorIs(t, err, ErrSignInRefused)
	assert.Equal(t, int32(1), calls.Load(), "a restart does not retry a refused sign-in")

	status = http.StatusOK
	writeAuth(t, dir, 2, chatGPTNow.Add(5*24*time.Hour))
	got, err := s.Token(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 2, tokenNumber(t, got.AccessToken), "a new sign-in clears the refusal")
}

func TestChatGPTSource_Refresh_once(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	s, dir := newChatGPTSource(t, func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			close(entered)
		}
		<-release
		_, _ = w.Write(refreshAnswer(2))
	})
	writeAuth(t, dir, 1, chatGPTNow.Add(time.Hour))

	var wg sync.WaitGroup
	tokens := make([]int, 5)
	for i := range tokens {
		wg.Go(func() {
			got, err := s.Token(t.Context())
			assert.NoError(t, err)
			tokens[i] = tokenNumber(t, got.AccessToken)
		})
	}
	<-entered
	close(release)
	wg.Wait()

	assert.Equal(t, int32(1), calls.Load())
	assert.Equal(t, []int{2, 2, 2, 2, 2}, tokens)
}

func TestChatGPTSource_Refresh_cancelledCaller(t *testing.T) {
	t.Parallel()

	entered, release := make(chan struct{}), make(chan struct{})
	s, dir := newChatGPTSource(t, func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		_, _ = w.Write(refreshAnswer(2))
	})
	writeAuth(t, dir, 1, chatGPTNow.Add(time.Hour))

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = s.Token(ctx)
	}()
	<-entered
	cancel()
	close(release)
	<-done

	saved, _, err := dir.LoadChatGPT("codex")
	require.NoError(t, err)
	assert.Equal(t, "r2", saved.RefreshToken, "the rotated refresh token is saved")
}

func TestChatGPTSource_Refresh_loginDuringRefresh(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		status int
	}{
		{"the refresh succeeds", http.StatusOK},
		{"the vendor refuses the refresh token codex just rotated", http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var dir *hoststate.Dir
			var s *ChatGPTSource
			s, dir = newChatGPTSource(t, func(w http.ResponseWriter, _ *http.Request) {
				writeAuth(t, dir, 9, chatGPTNow.Add(10*24*time.Hour))
				w.WriteHeader(tt.status)
				_, _ = w.Write(refreshAnswer(2))
			})
			writeAuth(t, dir, 1, chatGPTNow.Add(time.Hour))

			got, err := s.Token(t.Context())
			require.NoError(t, err)
			assert.Equal(t, 9, tokenNumber(t, got.AccessToken))

			saved, _, err := dir.LoadChatGPT("codex")
			require.NoError(t, err)
			assert.Equal(t, "r9", saved.RefreshToken, "the new login is not overwritten")
		})
	}
}

func newChatGPTSource(t *testing.T, handler http.HandlerFunc) (*ChatGPTSource, *hoststate.Dir) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	dir, err := hoststate.Open(t.TempDir())
	require.NoError(t, err)

	s := NewChatGPTSource(ChatGPTSourceOpts{
		Dir: dir, Runtime: "codex", ChatGPT: &ChatGPT{TokenURL: srv.URL, ClientID: "app_test"},
		HTTP: srv.Client(), Now: func() time.Time { return chatGPTNow },
	})
	return s, dir
}

func writeAuth(t *testing.T, dir *hoststate.Dir, n int, expires time.Time) {
	t.Helper()
	path := filepath.Join(dir.Root(), "runtimes", "codex", "auth.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	data, err := json.Marshal(map[string]any{"auth_mode": "chatgpt", "tokens": map[string]string{
		"id_token": idToken(), "access_token": accessToken(n, expires), "refresh_token": fmt.Sprintf("r%d", n),
		"account_id": "acc",
	}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o600))
}

func refreshAnswer(n int) []byte {
	data, _ := json.Marshal(map[string]string{
		"access_token": accessToken(n, chatGPTNow.Add(10*24*time.Hour)), "refresh_token": fmt.Sprintf("r%d", n),
		"id_token": idToken(),
	})
	return data
}

func accessToken(n int, expires time.Time) string {
	return jwt(map[string]any{"exp": expires.Unix(), "n": n})
}

func idToken() string {
	return jwt(map[string]any{"https://api.openai.com/auth": map[string]string{
		"chatgpt_plan_type": "plus", "chatgpt_account_id": "acc",
	}})
}

func tokenNumber(t *testing.T, token string) int {
	t.Helper()
	var claims struct {
		N int `json:"n"`
	}
	require.NoError(t, decodeJWT(token, &claims))
	return claims.N
}

func jwt(claims map[string]any) string {
	payload, _ := json.Marshal(claims)
	return "e30." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

func TestChatGPTSource_ChannelOffer(t *testing.T) {
	t.Parallel()

	var gotAuth, gotAccount, gotVersion string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotAccount = r.Header.Get("Authorization"), r.Header.Get("ChatGPT-Account-Id")
		gotVersion = r.URL.Query().Get("client_version")
		_, _ = w.Write([]byte(`{"models":[
			{"slug":"gpt-6-sol","visibility":"list","supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}]},
			{"slug":"gpt-6-luna","visibility":"hide","supported_reasoning_levels":[{"effort":"low"}]},
			{"slug":"gpt-6.2-sol","visibility":"list","supported_reasoning_levels":[{"effort":"low"}]}]}`))
	}))
	t.Cleanup(srv.Close)
	dir, err := hoststate.Open(t.TempDir())
	require.NoError(t, err)
	access := accessToken(1, chatGPTNow.Add(10*24*time.Hour))
	writeAuth(t, dir, 1, chatGPTNow.Add(10*24*time.Hour))
	s := NewChatGPTSource(ChatGPTSourceOpts{
		Dir: dir, Runtime: "codex", ChatGPT: &ChatGPT{Upstream: srv.URL, Path: "/backend-api/codex"},
		HTTP: srv.Client(), Now: func() time.Time { return chatGPTNow },
	})

	efforts := []Choice{{Value: "low", Name: "Low"}, {Value: "medium", Name: "Medium"}, {Value: "high", Name: "High"}}
	presets := Offer{
		Models: []Model{
			{Value: "gpt-6-sol", Name: "GPT-6 Sol", Efforts: efforts},
			{Value: "gpt-6-luna", Name: "GPT-6 Luna", Efforts: efforts},
			{Value: "gpt-5.5", Name: "GPT-5.5", Efforts: efforts},
		},
		DefaultModel: "gpt-5.5", DefaultEfforts: efforts,
	}

	got, err := s.ChannelOffer(t.Context(), "0.172.0", presets)
	require.NoError(t, err)

	assert.Equal(t, "Bearer "+access, gotAuth)
	assert.Equal(t, "acc", gotAccount)
	assert.Equal(t, "0.172.0", gotVersion)
	assert.Equal(t, []Model{{Value: "gpt-6-sol", Name: "GPT-6 Sol", Efforts: []Choice{efforts[0], efforts[2]}}}, got.Models,
		"only presets the channel lists, with the levels it supports")
	assert.Empty(t, got.DefaultModel, "a default the plan does not serve is not offered")
	assert.Empty(t, got.DefaultEfforts)
}
