package credentials

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/credentials/mocks"
	"github.com/desklet-io/desklet/internal/oauth"
)

var tsNow = time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)

func seed(t *testing.T, dir, access, refresh string, expiresAt time.Time) {
	t.Helper()
	require.NoError(t, NewStore(dir).Save(Credentials{
		Server:       "http://localhost",
		AccessToken:  access,
		RefreshToken: refresh,
		ExpiresAt:    expiresAt,
	}))
}

func newSource(dir string, r Refresher) *TokenSource {
	return NewTokenSource(TokenSourceOpts{Store: NewStore(dir), Refresher: r, Now: func() time.Time { return tsNow }})
}

func rotating(access, refresh string) *mocks.RefresherMock {
	return &mocks.RefresherMock{RefreshFunc: func(context.Context, string) (oauth.Token, error) {
		return oauth.Token{AccessToken: access, RefreshToken: refresh, TokenType: "Bearer", ExpiresIn: 3600}, nil
	}}
}

func TestTokenSource_Token(t *testing.T) {
	netErr := errors.New("dial tcp: connection refused")
	tests := []struct {
		name      string
		seed      bool
		expiresAt time.Time
		refresher *mocks.RefresherMock
		want      string
		wantErr   error
		wantCalls int
		wantFile  Credentials
	}{
		{
			name:      "fresh",
			seed:      true,
			expiresAt: tsNow.Add(2 * time.Minute),
			refresher: rotating("at2", "rt2"),
			want:      "at1",
			wantFile: Credentials{Server: "http://localhost", AccessToken: "at1", RefreshToken: "rt1",
				ExpiresAt: tsNow.Add(2 * time.Minute)},
		},
		{
			name:      "within 60s of expiry",
			seed:      true,
			expiresAt: tsNow.Add(30 * time.Second),
			refresher: rotating("at2", "rt2"),
			want:      "at2",
			wantCalls: 1,
			wantFile: Credentials{Server: "http://localhost", AccessToken: "at2", RefreshToken: "rt2",
				ExpiresAt: tsNow.Add(time.Hour)},
		},
		{
			name:      "refresher network error",
			seed:      true,
			expiresAt: tsNow.Add(-time.Minute),
			refresher: &mocks.RefresherMock{RefreshFunc: func(context.Context, string) (oauth.Token, error) {
				return oauth.Token{}, netErr
			}},
			wantErr:   netErr,
			wantCalls: 1,
			wantFile: Credentials{Server: "http://localhost", AccessToken: "at1", RefreshToken: "rt1",
				ExpiresAt: tsNow.Add(-time.Minute)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.seed {
				seed(t, dir, "at1", "rt1", tt.expiresAt)
			}
			got, err := newSource(dir, tt.refresher).Token(t.Context())
			require.Len(t, tt.refresher.RefreshCalls(), tt.wantCalls)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				require.NotErrorIs(t, err, ErrLoginRequired)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.want, got)
			}
			if tt.wantCalls > 0 {
				assert.Equal(t, "rt1", tt.refresher.RefreshCalls()[0].RefreshToken)
			}
			if tt.seed {
				c, err := NewStore(dir).Load()
				require.NoError(t, err)
				assert.Equal(t, tt.wantFile, c)
			}
		})
	}
}

func TestTokenSource_Token_shortLived(t *testing.T) {
	dir := t.TempDir()
	seed(t, dir, "at1", "rt1", tsNow.Add(-time.Second))
	now := tsNow
	calls := 0
	r := &mocks.RefresherMock{RefreshFunc: func(context.Context, string) (oauth.Token, error) {
		calls++
		return oauth.Token{AccessToken: fmt.Sprintf("at%d", calls+1), RefreshToken: "rt", ExpiresIn: 60}, nil
	}}
	ts := NewTokenSource(TokenSourceOpts{Store: NewStore(dir), Refresher: r, Now: func() time.Time { return now }})

	for _, step := range []struct {
		after time.Duration
		want  string
	}{{0, "at2"}, {0, "at2"}, {59 * time.Second, "at2"}, {60 * time.Second, "at3"}} {
		now = tsNow.Add(step.after)
		got, err := ts.Token(t.Context())
		require.NoError(t, err)
		assert.Equal(t, step.want, got, "after %s", step.after)
	}
	assert.Equal(t, 2, calls)
}

func TestTokenSource_serverChanged(t *testing.T) {
	dir := t.TempDir()
	seed(t, dir, "at1", "rt1", tsNow.Add(-time.Minute))
	r := rotating("at2", "rt2")
	ts := NewTokenSource(TokenSourceOpts{Server: "https://other.example", Store: NewStore(dir), Refresher: r,
		Now: func() time.Time { return tsNow }})

	_, err := ts.Token(t.Context())
	require.ErrorIs(t, err, ErrServerChanged)
	require.ErrorContains(t, err, "the login changed to another server: http://localhost, this command uses https://other.example")
	_, err = ts.Refresh(t.Context(), "at1")
	require.Error(t, err)
	assert.Empty(t, r.RefreshCalls())
}

func TestTokenSource_Refresh(t *testing.T) {
	t.Run("rejected equals the stored token", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		seed(t, dir, "at1", "rt1", tsNow.Add(time.Hour))
		r := rotating("at2", "rt2")
		got, err := newSource(dir, r).Refresh(t.Context(), "at1")
		require.NoError(t, err)
		assert.Equal(t, "at2", got)
		require.Len(t, r.RefreshCalls(), 1)
		assert.Equal(t, "rt1", r.RefreshCalls()[0].RefreshToken)
	})

	t.Run("a rotation keeps the reconnect secret", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, NewStore(dir).Save(Credentials{Server: "http://localhost", AccessToken: "at1",
			RefreshToken: "rt1", ExpiresAt: tsNow.Add(-time.Minute), Reconnect: "rc1"}))
		_, err := newSource(dir, rotating("at2", "rt2")).Token(t.Context())
		require.NoError(t, err)

		c, err := NewStore(dir).Load()
		require.NoError(t, err)
		assert.Equal(t, "rc1", c.Reconnect, "the refresh reply has no secret, and losing it loses the agents")
	})

	t.Run("read-only store", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("needs unix permissions enforced")
		}
		dir := t.TempDir()
		seed(t, dir, "at1", "rt1", tsNow.Add(-time.Minute))
		unlock, err := NewStore(dir).Lock(t.Context())
		require.NoError(t, err)
		unlock()
		require.NoError(t, os.Chmod(dir, 0o500))
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

		r := rotating("at2", "rt2")
		_, err = newSource(dir, r).Token(t.Context())
		require.ErrorIs(t, err, ErrNotWritable)
		assert.Empty(t, r.RefreshCalls())
	})

	t.Run("stale rejected token", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		seed(t, dir, "at2", "rt2", tsNow.Add(time.Hour))
		r := rotating("at3", "rt3")
		got, err := newSource(dir, r).Refresh(t.Context(), "at1")
		require.NoError(t, err)
		assert.Equal(t, "at2", got)
		assert.Empty(t, r.RefreshCalls())
	})

	t.Run("two sources refresh concurrently", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		seed(t, dir, "at1", "rt1", tsNow.Add(-time.Minute))
		r := &mocks.RefresherMock{RefreshFunc: func(context.Context, string) (oauth.Token, error) {
			time.Sleep(100 * time.Millisecond)
			return oauth.Token{AccessToken: "at2", RefreshToken: "rt2", ExpiresIn: 3600}, nil
		}}
		sources := []*TokenSource{newSource(dir, r), newSource(dir, r)}
		got := make([]string, len(sources))
		errs := make([]error, len(sources))
		var wg sync.WaitGroup
		for i, ts := range sources {
			wg.Go(func() { got[i], errs[i] = ts.Token(t.Context()) })
		}
		wg.Wait()
		require.NoError(t, errors.Join(errs...))
		assert.Equal(t, []string{"at2", "at2"}, got)
		assert.Len(t, r.RefreshCalls(), 1)

		c, err := NewStore(dir).Load()
		require.NoError(t, err)
		assert.Equal(t, "at2", c.AccessToken)
		assert.Equal(t, "rt2", c.RefreshToken)
	})

	t.Run("ctx canceled during refresh", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		seed(t, dir, "at1", "rt1", tsNow.Add(-time.Minute))
		ctx, cancel := context.WithCancel(t.Context())
		r := &mocks.RefresherMock{RefreshFunc: func(rctx context.Context, _ string) (oauth.Token, error) {
			cancel()
			if err := rctx.Err(); err != nil {
				return oauth.Token{}, err
			}
			return oauth.Token{AccessToken: "at2", RefreshToken: "rt2", ExpiresIn: 3600}, nil
		}}
		got, err := newSource(dir, r).Refresh(ctx, "at1")
		require.NoError(t, err)
		assert.Equal(t, "at2", got)

		c, err := NewStore(dir).Load()
		require.NoError(t, err)
		assert.Equal(t, "at2", c.AccessToken)
		assert.Equal(t, "rt2", c.RefreshToken)
		assert.Equal(t, tsNow.Add(time.Hour), c.ExpiresAt)
	})

	t.Run("no rotated refresh token keeps the old one", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		seed(t, dir, "at1", "rt1", tsNow.Add(-time.Minute))
		r := &mocks.RefresherMock{RefreshFunc: func(context.Context, string) (oauth.Token, error) {
			return oauth.Token{AccessToken: "at2", ExpiresIn: 3600}, nil
		}}
		got, err := newSource(dir, r).Refresh(t.Context(), "at1")
		require.NoError(t, err)
		assert.Equal(t, "at2", got)

		c, err := NewStore(dir).Load()
		require.NoError(t, err)
		assert.Equal(t, "rt1", c.RefreshToken)
	})

	t.Run("invalid_grant adopts a newer pair", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		seed(t, dir, "at1", "rt1", tsNow.Add(-time.Minute))
		r := &mocks.RefresherMock{RefreshFunc: func(context.Context, string) (oauth.Token, error) {
			seed(t, dir, "at2", "rt2", tsNow.Add(time.Hour))
			return oauth.Token{}, fmt.Errorf("refresh token: %w", oauth.ErrInvalidGrant)
		}}
		got, err := newSource(dir, r).Refresh(t.Context(), "at1")
		require.NoError(t, err)
		assert.Equal(t, "at2", got)
		assert.Len(t, r.RefreshCalls(), 1)
	})

	t.Run("invalid_grant without a newer pair", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		seed(t, dir, "at1", "rt1", tsNow.Add(-time.Minute))
		r := &mocks.RefresherMock{RefreshFunc: func(context.Context, string) (oauth.Token, error) {
			return oauth.Token{}, fmt.Errorf("refresh token: %w", oauth.ErrInvalidGrant)
		}}
		_, err := newSource(dir, r).Refresh(t.Context(), "at1")
		require.ErrorIs(t, err, ErrLoginRequired)

		c, err := NewStore(dir).Load()
		require.NoError(t, err)
		assert.Equal(t, "rt1", c.RefreshToken)
	})

	t.Run("lock held longer than the bound", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		seed(t, dir, "at1", "rt1", tsNow.Add(-time.Minute))
		unlock, err := NewStore(dir).Lock(t.Context())
		require.NoError(t, err)
		defer unlock()

		r := rotating("at2", "rt2")
		ts := newSource(dir, r)
		ts.lockTimeout = 100 * time.Millisecond
		start := time.Now()
		_, err = ts.Refresh(t.Context(), "at1")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Less(t, time.Since(start), 2*time.Second)
		assert.Empty(t, r.RefreshCalls())
	})
}
