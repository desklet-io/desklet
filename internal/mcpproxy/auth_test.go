package mcpproxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/oauth"
)

type authEnv struct {
	fake    *fakedesklet.Server
	dir     string
	handler *tokenHandler
}

func newAuthEnv(t *testing.T) (env authEnv, access string) {
	t.Helper()
	fake := fakedesklet.New(t, fakedesklet.Opts{})
	access, refresh := fake.IssueTokens(fakedesklet.ModeAppend)
	dir := t.TempDir()
	require.NoError(t, credentials.NewStore(dir).Save(credentials.Credentials{
		Server: fake.URL(), AccessToken: access, RefreshToken: refresh, ExpiresAt: time.Now().Add(time.Hour),
	}))
	return authEnv{fake: fake, dir: dir, handler: handlerFor(fake.URL(), fake.URL(), dir)}, access
}

func handlerFor(server, tokenURL, dir string) *tokenHandler {
	return &tokenHandler{tokens: credentials.NewTokenSource(credentials.TokenSourceOpts{
		Server:    server,
		Store:     credentials.NewStore(dir),
		Refresher: oauth.New(oauth.Opts{BaseURL: tokenURL}),
	})}
}

func (e authEnv) token(t *testing.T) string {
	t.Helper()
	ts, err := e.handler.TokenSource(t.Context())
	require.NoError(t, err)
	tok, err := ts.Token()
	require.NoError(t, err)
	assert.Equal(t, "Bearer", tok.TokenType)
	return tok.AccessToken
}

type trackedBody struct {
	io.Reader
	closed bool
}

func (b *trackedBody) Close() error {
	b.closed = true
	return nil
}

func TestTokenHandler_TokenSource(t *testing.T) {
	t.Parallel()
	env, access := newAuthEnv(t)
	require.Equal(t, access, env.token(t))

	require.NoError(t, credentials.NewStore(env.dir).Save(credentials.Credentials{
		Server: env.fake.URL(), AccessToken: "at_other", RefreshToken: "rt_other", ExpiresAt: time.Now().Add(time.Hour),
	}))

	assert.Equal(t, "at_other", env.token(t), "a pair rotated on disk by another process is served without a refresh")
	assert.Zero(t, env.fake.RefreshGrants())
}

func TestTokenHandler_Authorize(t *testing.T) {
	t.Parallel()
	env, access := newAuthEnv(t)
	req := httptest.NewRequest(http.MethodPost, "http://desklet.test/mcp", http.NoBody)
	req.Header.Set("Authorization", "Bearer "+access)
	body := &trackedBody{Reader: strings.NewReader(`{"error":"x"}`)}
	resp := &http.Response{StatusCode: http.StatusForbidden, Status: http.StatusText(http.StatusForbidden), Body: body}

	err := env.handler.Authorize(t.Context(), req, resp)
	require.ErrorContains(t, err, http.StatusText(http.StatusForbidden))
	assert.True(t, body.closed)
	assert.Zero(t, env.fake.RefreshGrants(), "only a 401 refreshes the sign-in")
	for _, r := range env.fake.Requests() {
		assert.NotEqual(t, "/oauth/token", r.Path)
	}
}
