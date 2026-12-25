package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/fakedesklet"
)

func runLogout(c Common) error {
	cmd := &LogoutCommand{}
	cmd.SetCommon(c)
	return cmd.Execute(nil)
}

func TestLogoutCommand_Execute(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		json        bool
		failRevoke  bool
		wantStdout  string
		wantStderr  string
		wantRevoked bool
	}{
		{name: "human", wantStdout: "Logged out of %s.\n", wantRevoked: true},
		{name: "json", json: true, wantStdout: `{"schemaVersion":1,"loggedOut":true,"revoked":true}`, wantRevoked: true},
		{
			name: "revoke fails", json: true, failRevoke: true, wantStdout: `{"schemaVersion":1,"loggedOut":true,"revoked":false}`,
			wantStderr: "remove the connection in Settings → Agents",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := fakedesklet.New(t, fakedesklet.Opts{})
			c := loggedIn(t, srv, fakedesklet.ModeAppend)
			c.JSON = tc.json
			creds, err := credentials.NewStore(c.ConfigDir).Load()
			require.NoError(t, err)
			if tc.failRevoke {
				srv.FailNext(http.MethodPost, "/oauth/revoke", http.StatusBadGateway, "<html>bad gateway</html>", nil)
			}

			require.NoError(t, runLogout(c))

			if tc.json {
				assert.JSONEq(t, tc.wantStdout, stdout(c))
			} else {
				assert.Equal(t, strings.ReplaceAll(tc.wantStdout, "%s", srv.URL()), stdout(c))
			}
			if tc.wantStderr != "" {
				assert.Contains(t, stderr(c), tc.wantStderr)
			} else {
				assert.Empty(t, stderr(c))
			}
			assert.NotContains(t, stderr(c), creds.RefreshToken)
			_, err = credentials.NewStore(c.ConfigDir).Load()
			require.ErrorIs(t, err, credentials.ErrNotLoggedIn)

			if tc.wantRevoked {
				assert.Equal(t, []fakedesklet.Revocation{{Token: creds.RefreshToken, Hint: "refresh_token"}}, srv.Revocations())
				assert.Equal(t, http.StatusUnauthorized, getDesks(t, srv, creds.AccessToken))
			} else {
				assert.Equal(t, http.StatusOK, getDesks(t, srv, creds.AccessToken))
			}
		})
	}
}

func TestLogoutCommand_Execute_notLoggedIn(t *testing.T) {
	t.Parallel()
	c := Common{Ctx: t.Context(), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, ConfigDir: t.TempDir(), JSON: true}
	require.NoError(t, runLogout(c))
	var got logoutView
	require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got))
	assert.Equal(t, logoutView{}, got)
	assert.Empty(t, stderr(c))
}

func TestLogoutCommand_Execute_unreadable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "credentials.json"), []byte("{not json"), 0o600))
	c := Common{Ctx: t.Context(), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, ConfigDir: dir}

	require.NoError(t, runLogout(c))

	assert.Equal(t, "Logged out.\n", stdout(c))
	assert.Contains(t, stderr(c), "warning: removing unreadable credentials")
	_, err := credentials.NewStore(dir).Load()
	require.ErrorIs(t, err, credentials.ErrNotLoggedIn)
}

func getDesks(t *testing.T, srv *fakedesklet.Server, access string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL()+fakedesklet.APIPrefix+"/desks", http.NoBody)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+access)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp.StatusCode
}
