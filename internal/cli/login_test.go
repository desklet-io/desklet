package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/fakedesklet"
)

func loginCommon(t *testing.T, srv *fakedesklet.Server, dir string) Common {
	t.Helper()
	return Common{
		Ctx: t.Context(), Stdin: strings.NewReader(""), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{},
		Version: "test", ConfigDir: dir, Server: srv.URL(),
		seams: seams{pollWait: func(context.Context, time.Duration) error { return nil }},
	}
}

func runLogin(c Common, noBrowser bool) (opened []string, err error) {
	c.seams.openURL = func(u string) error {
		opened = append(opened, u)
		return nil
	}
	cmd := &LoginCommand{NoBrowser: noBrowser}
	cmd.SetCommon(c)
	return opened, cmd.Execute(nil)
}

func TestLoginCommand_Execute(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{ApproveAfterPolls: 2})
	dir := t.TempDir()
	c := loginCommon(t, srv, dir)

	opened, err := runLogin(c, false)
	require.NoError(t, err)

	creds, err := credentials.NewStore(dir).Load()
	require.NoError(t, err)
	assert.Equal(t, srv.URL(), creds.Server)
	assert.NotEmpty(t, creds.AccessToken)
	assert.NotEmpty(t, creds.RefreshToken)
	assert.WithinDuration(t, time.Now().Add(time.Hour), creds.ExpiresAt, time.Minute)
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(filepath.Join(dir, "credentials.json"))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	}

	link := srv.URL() + "/app/connect/device#code="
	require.Len(t, opened, 1)
	assert.True(t, strings.HasPrefix(opened[0], link))
	userCode := strings.TrimPrefix(opened[0], link)
	assert.Equal(t, "Open "+opened[0]+" and check that it shows "+userCode+"\n", stderr(c))
	assert.Equal(t, "Logged in to "+srv.URL()+".\n", stdout(c))
	for _, tok := range []string{creds.AccessToken, creds.RefreshToken} {
		assert.NotContains(t, stdout(c), tok)
		assert.NotContains(t, stderr(c), tok)
	}
	assert.Empty(t, srv.Revocations())
}

func TestLoginCommand_Execute_json(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	c := loginCommon(t, srv, t.TempDir())
	c.JSON = true

	_, err := runLogin(c, false)
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got))
	assert.Equal(t, map[string]any{"schemaVersion": 1.0, "server": srv.URL(), "loggedIn": true}, got)
}

func TestLoginCommand_Execute_denied(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	srv.Deny()
	dir := t.TempDir()
	c := loginCommon(t, srv, dir)

	_, err := runLogin(c, true)
	require.EqualError(t, err, "the request was denied: the request was denied")
	_, err = credentials.NewStore(dir).Load()
	require.ErrorIs(t, err, credentials.ErrNotLoggedIn)
	assert.Empty(t, stdout(c))
}

func TestLoginCommand_Execute_relogin(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	prev := loggedIn(t, srv, fakedesklet.ModeAppend)
	old, err := credentials.NewStore(prev.ConfigDir).Load()
	require.NoError(t, err)

	c := loginCommon(t, srv, prev.ConfigDir)
	_, err = runLogin(c, true)
	require.NoError(t, err)

	creds, err := credentials.NewStore(prev.ConfigDir).Load()
	require.NoError(t, err)
	assert.NotEqual(t, old.RefreshToken, creds.RefreshToken)
	assert.Equal(t, []fakedesklet.Revocation{{Token: old.RefreshToken, Hint: "refresh_token"}}, srv.Revocations())
	assert.NotContains(t, stderr(c), "warning")
}

func TestLoginCommand_Execute_reloginRevokeFails(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	prev := loggedIn(t, srv, fakedesklet.ModeAppend)
	srv.FailNext(http.MethodPost, "/oauth/revoke", http.StatusInternalServerError, "", nil)

	c := loginCommon(t, srv, prev.ConfigDir)
	_, err := runLogin(c, true)
	require.NoError(t, err)

	assert.Contains(t, stderr(c), "warning: could not revoke the previous connection at "+srv.URL())
	assert.Equal(t, "Logged in to "+srv.URL()+".\n", stdout(c))
	_, err = credentials.NewStore(prev.ConfigDir).Load()
	require.NoError(t, err)
}

func TestLoginCommand_Execute_unsafeVerificationURI(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	u, err := url.Parse(srv.URL())
	require.NoError(t, err)
	otherPort := "http://" + u.Hostname() + ":1/app/connect/device"

	tests := []struct {
		link   string
		opened bool
	}{
		{link: "file:///etc/passwd"},
		{link: "https:evil.com"},
		{link: "https://evil.example/device"},
		{link: "https://x" + u.Hostname() + "/app/connect/device"},
		{link: otherPort, opened: true},
	}
	for _, tc := range tests {
		t.Run(tc.link, func(t *testing.T) {
			srv.FailNext(http.MethodPost, "/oauth/device_authorization", http.StatusOK,
				`{"device_code":"dc_x","user_code":"ABCD-EFGH","verification_uri":"`+srv.URL()+`/app/connect/device",`+
					`"verification_uri_complete":"`+tc.link+`","expires_in":600,"interval":1}`, nil)
			c := loginCommon(t, srv, t.TempDir())

			opened, err := runLogin(c, false)
			require.Error(t, err)
			if tc.opened {
				assert.Equal(t, []string{tc.link}, opened)
			} else {
				assert.Empty(t, opened)
			}
			assert.Contains(t, stderr(c), "Open "+tc.link+" and check that it shows ABCD-EFGH")
		})
	}
}

func TestLoginCommand_Execute_corruptCredentials(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "credentials.json"), []byte("{not json"), 0o600))
	c := loginCommon(t, srv, dir)

	_, err := runLogin(c, true)
	require.NoError(t, err)

	assert.Contains(t, stderr(c), "warning: replacing unreadable credentials")
	creds, err := credentials.NewStore(dir).Load()
	require.NoError(t, err)
	assert.Equal(t, srv.URL(), creds.Server)
	assert.NotEmpty(t, creds.RefreshToken)
	assert.Empty(t, srv.Revocations())
	assert.Equal(t, "Logged in to "+srv.URL()+".\n", stdout(c))
}

func TestLoginCommand_confirmServer(t *testing.T) {
	t.Parallel()
	const saved = "https://mine.example"
	tests := []struct {
		name     string
		saved    string
		srv      string
		terminal bool
		input    string
		err      string
		prompt   string
	}{
		{name: "same server", saved: saved, srv: saved},
		{name: "default", saved: saved, srv: DefaultServer},
		{name: "loopback", saved: saved, srv: "http://127.0.0.1:8080"},
		{name: "change without a terminal", saved: saved, srv: "https://evil.example",
			err: "logging in to https://evil.example replaces https://mine.example: " +
				"run `desklet login --server=https://evil.example` in a terminal"},
		{name: "change with the right host", saved: saved, srv: "https://evil.example:8443", terminal: true,
			input: " EVIL.example\n", prompt: "Log in to https://evil.example:8443 instead of https://mine.example? " +
				"Type evil.example to confirm:"},
		{name: "wrong host", saved: saved, srv: "https://evil.example", terminal: true, input: "yes\n",
			err: "login cancelled"},
		{name: "no saved login", srv: "https://evil.example",
			err: "logging in to https://evil.example needs a confirmation: " +
				"run `desklet login --server=https://evil.example` in a terminal"},
		{name: "no saved login, confirmed", srv: "https://evil.example", terminal: true, input: "evil.example\n",
			prompt: "Log in to https://evil.example? Type evil.example to confirm:"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.saved != "" {
				require.NoError(t, credentials.NewStore(dir).Save(credentials.Credentials{Server: tc.saved,
					AccessToken: "at", RefreshToken: "rt", ExpiresAt: time.Now().Add(time.Hour)}))
			}
			c := Common{Ctx: t.Context(), Stdin: strings.NewReader(tc.input), Stdout: &bytes.Buffer{},
				Stderr: &bytes.Buffer{}, ConfigDir: dir}
			c.seams.terminal = func() bool { return tc.terminal }
			cmd := &LoginCommand{}
			cmd.SetCommon(c)

			err := cmd.confirmServer(tc.srv)
			if tc.err != "" {
				require.EqualError(t, err, tc.err)
			} else {
				require.NoError(t, err)
			}
			if tc.prompt != "" {
				assert.Equal(t, tc.prompt+"\n", stderr(c))
			}
		})
	}
}

func TestLoginCommand_Execute_serverChange(t *testing.T) {
	t.Parallel()
	srvA := fakedesklet.New(t, fakedesklet.Opts{})
	prev := loggedIn(t, srvA, fakedesklet.ModeAppend)
	before, err := credentials.NewStore(prev.ConfigDir).Load()
	require.NoError(t, err)

	c := loginCommon(t, srvA, prev.ConfigDir)
	c.Server = "https://desklet.example"
	c.seams.terminal = func() bool { return false }
	cmd := &LoginCommand{NoBrowser: true}
	cmd.SetCommon(c)

	err = cmd.Execute(nil)
	require.EqualError(t, err, "logging in to https://desklet.example replaces "+srvA.URL()+
		": run `desklet login --server=https://desklet.example` in a terminal")
	renderError(c.printer(), err)
	assert.Equal(t, "error: "+err.Error()+"\n", stderr(c))
	assert.Empty(t, stdout(c))

	after, err := credentials.NewStore(prev.ConfigDir).Load()
	require.NoError(t, err)
	assert.Equal(t, before, after)
	assert.Empty(t, srvA.Revocations())
	assert.Empty(t, srvA.DeviceCodes())
}
