package credentials

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/desklet-io/desklet/internal/oauth"
)

//go:generate go tool moq -skip-ensure -out mocks/refresher.go -pkg mocks . Refresher

const (
	expiryMargin    = 60 * time.Second
	criticalTimeout = 20 * time.Second
)

var ErrLoginRequired = errors.New("the connection was revoked or expired: run `desklet login`")

var ErrServerChanged = errors.New("the login changed to another server")

type Refresher interface {
	Refresh(ctx context.Context, refreshToken string) (oauth.Token, error)
}

type TokenSourceOpts struct {
	Server    string
	Store     *Store
	Refresher Refresher
	Now       func() time.Time
}

type TokenSource struct {
	server      string
	store       *Store
	refresher   Refresher
	now         func() time.Time
	lockTimeout time.Duration

	mu          sync.Mutex
	refreshed   string
	refreshedAt time.Time
}

func NewTokenSource(opts TokenSourceOpts) *TokenSource {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &TokenSource{
		server: opts.Server, store: opts.Store, refresher: opts.Refresher, now: opts.Now, lockTimeout: criticalTimeout,
	}
}

func (ts *TokenSource) Token(ctx context.Context) (string, error) {
	c, err := ts.load()
	if err != nil {
		return "", err
	}
	if ts.fresh(c) {
		return c.AccessToken, nil
	}
	return ts.Refresh(ctx, "")
}

func (ts *TokenSource) Refresh(ctx context.Context, rejected string) (string, error) {
	lockCtx, cancel := context.WithTimeout(ctx, ts.lockTimeout)
	defer cancel()
	unlock, err := ts.store.Lock(lockCtx)
	if err != nil {
		return "", err
	}
	defer unlock()

	c, err := ts.load()
	if err != nil {
		return "", err
	}
	if ts.fresh(c) && c.AccessToken != rejected {
		return c.AccessToken, nil
	}

	p, err := ts.store.prepare()
	if err != nil {
		return "", err
	}
	defer p.abort()

	rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), criticalTimeout)
	defer rcancel()
	tok, err := ts.refresher.Refresh(rctx, c.RefreshToken)
	if errors.Is(err, oauth.ErrInvalidGrant) {
		return ts.adopt(c)
	}
	if err != nil {
		return "", err
	}

	next := Credentials{
		Server:       c.Server,
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		ExpiresAt:    tok.Expiry(ts.now()),
		Reconnect:    c.Reconnect,
	}
	if next.RefreshToken == "" {
		next.RefreshToken = c.RefreshToken
	}
	if err := p.commit(next); err != nil {
		return "", fmt.Errorf("save rotated tokens: %w", err)
	}

	ts.mu.Lock()
	ts.refreshed, ts.refreshedAt = next.AccessToken, ts.now()
	ts.mu.Unlock()
	return next.AccessToken, nil
}

func (ts *TokenSource) load() (Credentials, error) {
	c, err := ts.store.Load()
	if err != nil {
		return Credentials{}, err
	}
	if ts.server != "" && c.Server != ts.server {
		return Credentials{}, fmt.Errorf("%w: %s, this command uses %s", ErrServerChanged, c.Server, ts.server)
	}
	return c, nil
}

func (ts *TokenSource) adopt(used Credentials) (string, error) {
	c, err := ts.store.Load()
	if err != nil {
		return "", err
	}
	if c.RefreshToken != used.RefreshToken || c.AccessToken != used.AccessToken {
		return c.AccessToken, nil
	}
	return "", ErrLoginRequired
}

func (ts *TokenSource) fresh(c Credentials) bool {
	now := ts.now()
	if c.AccessToken == "" || !c.ExpiresAt.After(now) {
		return false
	}
	if c.ExpiresAt.After(now.Add(expiryMargin)) {
		return true
	}

	// a token that lives no longer than the margin would otherwise be refreshed on every call
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return c.AccessToken == ts.refreshed && now.Sub(ts.refreshedAt) < expiryMargin
}
