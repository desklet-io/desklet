package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/host"
	"github.com/desklet-io/desklet/internal/hoststate"
)

func runConnect(c Common, cmd HostConnectCommand) error {
	cmd.NoBrowser = true
	return runCmd(c, &cmd)
}

func TestHostConnectCommand_Execute(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		eval      host.Evaluation
		failState bool
		allowed   bool
		protected string
		want      []string
		absent    []string
	}{
		{name: "protected", eval: host.Evaluation{State: hoststate.ProtectionOn, Mechanism: "seatbelt"},
			protected: "seatbelt",
			want: []string{"desklet host login <program> --key", "desklet host folder add", "desklet host install",
				"Then add an agent in Desklet: Settings → Agents → Add an agent."},
			absent: []string{"allow-unprotected", "desklet host doctor"}},
		{name: "not protected", eval: host.Evaluation{State: hoststate.ProtectionUnavailable, Reason: "No sandbox here."},
			protected: "none",
			want: []string{"desklet host doctor                   not protected (No sandbox here): see how to fix it",
				"desklet host allow-unprotected", "desklet host login <program>   ", "desklet host install"},
			absent: []string{"--key"}},
		{name: "not protected, already allowed", eval: host.Evaluation{State: hoststate.ProtectionUnavailable,
			Reason: "No sandbox here."}, allowed: true, protected: "none",
			want:   []string{"not protected (No sandbox here)", "desklet host login <program>"},
			absent: []string{"allow-unprotected", "--key"}},
		{name: "unknown", eval: host.Evaluation{State: hoststate.ProtectionOn, Mechanism: "seatbelt"}, failState: true,
			want:   []string{"desklet host doctor", "desklet host login <program> --key", "desklet host install"},
			absent: []string{"allow-unprotected", "not protected"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := fakedesklet.New(t, fakedesklet.Opts{ApproveAfterPolls: 2})
			if tc.failState {
				srv.FailNext(http.MethodPut, fakedesklet.HostPrefix+"/state", http.StatusBadRequest, `{"error":"bad"}`, nil)
			}
			c, env := hostCommon(t, srv)
			c.seams.protection = evaluates(tc.eval)
			if tc.allowed {
				_, err := env.dir.UpdateConfig(t.Context(), func(cfg *hoststate.Config) error {
					now := time.Now()
					cfg.UnprotectedAllowedAt = &now
					return nil
				})
				require.NoError(t, err)
			}

			require.NoError(t, runConnect(c, HostConnectCommand{Name: "Studio"}))

			creds, err := env.dir.Store().Load()
			require.NoError(t, err)
			assert.Equal(t, srv.URL(), creds.Server)
			_, err = credentials.NewStore(c.ConfigDir).Load()
			require.ErrorIs(t, err, credentials.ErrNotLoggedIn, "the CLI's own login stays untouched")

			conn, err := env.dir.LoadConnection()
			require.NoError(t, err)
			assert.NotEmpty(t, conn.Generation)
			cfg, err := env.dir.LoadConfig()
			require.NoError(t, err)
			assert.Equal(t, "Studio", cfg.Name)

			if !tc.failState {
				st := srv.HostState()
				require.NotNil(t, st)
				assert.Equal(t, "Studio", st.Name)
				assert.Equal(t, tc.protected, st.Protection)
				require.Len(t, st.Folders, 1)
				assert.True(t, st.Folders[0].Own, "the first report carries the folder for desk-only agents")
			}
			assert.Contains(t, stdout(c), "Added "+displayPath(filepath.Join(env.home, "Desklet"))+
				", an empty folder for agents that work only with your desks.")

			assert.Contains(t, stderr(c), `This computer will show in Desklet as "Studio".`)
			assert.Contains(t, stdout(c), `Connected this computer to `+srv.URL()+` as "Studio".`)
			for _, w := range tc.want {
				assert.Contains(t, stdout(c), w)
			}
			for _, w := range tc.absent {
				assert.NotContains(t, stdout(c), w)
			}
			for _, tok := range []string{creds.AccessToken, creds.RefreshToken} {
				assert.NotContains(t, stdout(c)+stderr(c), tok)
			}
		})
	}
}

func TestHostConnectCommand_Execute_json(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	c, _ := hostCommon(t, srv)
	c.JSON = true

	require.NoError(t, runConnect(c, HostConnectCommand{Name: "Studio"}))

	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got))
	assert.Equal(t, map[string]any{
		"schemaVersion": 1.0, "server": srv.URL(), "connected": true, "host": map[string]any{"id": srv.HostID(), "name": "Studio"},
	}, got)
}

func TestHostConnectCommand_Execute_refused(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		setup   func(srv *fakedesklet.Server)
		err     string
		revoked string
	}{
		{name: "denied", setup: func(srv *fakedesklet.Server) { srv.Deny() },
			err: "the request was denied: the request was denied"},
		{name: "a token without the host scope", setup: func(srv *fakedesklet.Server) {
			srv.FailNext(http.MethodPost, "/oauth/token", http.StatusOK,
				`{"access_token":"at_x","token_type":"Bearer","expires_in":3600,"refresh_token":"rt_x"}`, nil)
		}, err: "this Desklet server does not support computers yet", revoked: "rt_x"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := fakedesklet.New(t, fakedesklet.Opts{})
			tc.setup(srv)
			c, env := hostCommon(t, srv)

			require.EqualError(t, runConnect(c, HostConnectCommand{}), tc.err)

			_, err := env.dir.Store().Load()
			require.ErrorIs(t, err, credentials.ErrNotLoggedIn)
			conn, err := env.dir.LoadConnection()
			require.NoError(t, err)
			assert.Empty(t, conn.Generation)
			assert.Empty(t, stdout(c))
			if tc.revoked != "" {
				require.Len(t, srv.Revocations(), 1)
				assert.Equal(t, tc.revoked, srv.Revocations()[0].Token)
			}
		})
	}
}

func TestHostConnectCommand_Execute_verificationURI(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	page := srv.URL() + "/app/connect/device"
	tests := []struct {
		name      string
		link      string
		json      bool
		noBrowser bool
		opened    bool
		fails     bool
		prompt    string
	}{
		{name: "other host", link: "https://evil.example/device",
			prompt: "Open this page: https://evil.example/device\nType this code on it:"},
		{name: "server page", link: page, opened: true, prompt: "Type this code on the page that opens (" + page + "):"},
		{name: "the browser does not open", link: page, fails: true, opened: true,
			prompt: "Open this page: " + page + "\nType this code on it:"},
		{name: "no browser json", link: page, json: true, noBrowser: true,
			prompt: "Open this page: " + page + "\nType this code on it:"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv.FailNext(http.MethodPost, "/oauth/device_authorization", http.StatusOK,
				`{"device_code":"dc_x","user_code":"ABCD-EFGH","verification_uri":"`+tc.link+`",`+
					`"verification_uri_complete":"`+page+`#code=ABCD-EFGH","expires_in":600,"interval":1}`, nil)
			c, _ := hostCommon(t, srv)
			c.JSON = tc.json
			var opened []string
			c.seams.openURL = func(u string) error {
				opened = append(opened, u)
				if tc.fails {
					return errors.New("no browser")
				}
				return nil
			}
			cmd := &HostConnectCommand{NoBrowser: tc.noBrowser}

			require.Error(t, runCmd(c, cmd))

			if tc.opened {
				assert.Equal(t, []string{tc.link}, opened, "a computer's page never carries the code")
			} else {
				assert.Empty(t, opened)
			}
			assert.Contains(t, stderr(c), tc.prompt+"\n\n    ABCD-EFGH\n\n", "the code is typed by hand, so it stands apart")
			assert.NotContains(t, stdout(c), "ABCD-EFGH")
		})
	}
}

func TestHostConnectCommand_Execute_reconnect(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	c, env := hostCommon(t, srv)
	require.NoError(t, runConnect(c, HostConnectCommand{Name: "Studio"}))
	first, err := env.dir.Store().Load()
	require.NoError(t, err)
	firstConn, err := env.dir.LoadConnection()
	require.NoError(t, err)
	firstHost := srv.HostID()

	err = runConnect(c, HostConnectCommand{})
	require.ErrorContains(t, err, `already connected to `+srv.URL()+` as "Studio"`)
	err = runConnect(c, HostConnectCommand{Name: "Laptop"})
	require.ErrorContains(t, err, `already connected to `+srv.URL()+` as "Studio"`, "the name it is connected as")
	assert.Empty(t, srv.Revocations())

	require.NoError(t, runConnect(c, HostConnectCommand{Force: true}))

	require.NotEmpty(t, first.Reconnect)
	assert.Equal(t, []string{first.Reconnect}, srv.Reconnects(), "the stored secret asks for the same computer")
	next, err := env.dir.Store().Load()
	require.NoError(t, err)
	assert.NotEqual(t, first.Reconnect, next.Reconnect, "the server's new secret is stored")
	require.Len(t, srv.Revocations(), 1)
	assert.Equal(t, first.RefreshToken, srv.Revocations()[0].Token)
	conn, err := env.dir.LoadConnection()
	require.NoError(t, err)
	assert.NotEqual(t, firstConn.Generation, conn.Generation, "a running host restarts its session on it")
	assert.Equal(t, firstHost, srv.HostID())
	assert.Equal(t, "Studio", srv.HostState().Name, "the saved name is kept")
}

func TestHostConnectCommand_Execute_permissions(t *testing.T) {
	t.Parallel()
	allow := func(t *testing.T, env hostEnv) {
		_, err := env.dir.UpdateConfig(t.Context(), func(cfg *hoststate.Config) error {
			now := time.Now()
			cfg.UnprotectedAllowedAt, cfg.FullAccessAllowedAt = &now, &now
			return nil
		})
		require.NoError(t, err)
	}

	tests := []struct {
		name    string
		prepare func(t *testing.T, c Common, env hostEnv, srv *fakedesklet.Server)
		kept    bool
	}{
		{name: "the same computer keeps them", kept: true,
			prepare: func(t *testing.T, c Common, env hostEnv, _ *fakedesklet.Server) {
				require.NoError(t, runConnect(c, HostConnectCommand{}))
				allow(t, env)
			}},
		{name: "allowed before the first connection", kept: true,
			prepare: func(t *testing.T, _ Common, env hostEnv, _ *fakedesklet.Server) { allow(t, env) }},
		{name: "another account gets none",
			prepare: func(t *testing.T, c Common, env hostEnv, srv *fakedesklet.Server) {
				require.NoError(t, runConnect(c, HostConnectCommand{}))
				allow(t, env)
				srv.SwitchAccount()
			}},
		{name: "a connection made after reset-identity gets none",
			prepare: func(t *testing.T, c Common, env hostEnv, _ *fakedesklet.Server) {
				require.NoError(t, runConnect(c, HostConnectCommand{}))
				allow(t, env)
				require.NoError(t, runCmd(c, &HostResetIdentityCommand{}))
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := fakedesklet.New(t, fakedesklet.Opts{})
			c, env := hostCommon(t, srv)
			tc.prepare(t, c, env, srv)

			require.NoError(t, runConnect(c, HostConnectCommand{Force: true}))

			cfg, err := env.dir.LoadConfig()
			require.NoError(t, err)
			assert.Equal(t, tc.kept, cfg.UnprotectedAllowedAt != nil)
			assert.Equal(t, tc.kept, cfg.FullAccessAllowedAt != nil)
			assert.Equal(t, !tc.kept, strings.Contains(stderr(c),
				"no longer applies. To allow it again, run:\n  desklet host allow-unprotected\n  desklet host allow-full-access\n"))
		})
	}
}

func TestHostConnectCommand_Execute_otherServer(t *testing.T) {
	t.Parallel()
	first := fakedesklet.New(t, fakedesklet.Opts{})
	c, env := hostCommon(t, first)
	require.NoError(t, runConnect(c, HostConnectCommand{Name: "Studio"}))
	creds, err := env.dir.Store().Load()
	require.NoError(t, err)
	require.NotEmpty(t, creds.Reconnect)

	other := fakedesklet.New(t, fakedesklet.Opts{})
	c.Server = other.URL()
	require.NoError(t, runConnect(c, HostConnectCommand{Force: true}))

	assert.Empty(t, other.Reconnects(), "the secret that restores the computer never goes to another server")
}

func TestHostConnectCommand_Execute_connectAgain(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	c, env := hostCommon(t, srv)
	require.NoError(t, runConnect(c, HostConnectCommand{Name: "Studio"}))
	first, err := env.dir.Store().Load()
	require.NoError(t, err)
	require.NoError(t, env.dir.SaveStatus(hoststate.Status{State: hoststate.StateConnectAgain}))

	require.NoError(t, runConnect(c, HostConnectCommand{}), "a signed-out computer connects again without --force")
	assert.Equal(t, []string{first.Reconnect}, srv.Reconnects())
}

func TestHostConnectCommand_Execute_hostRunning(t *testing.T) {
	t.Parallel()

	t.Run("no report", func(t *testing.T) {
		t.Parallel()
		srv := fakedesklet.New(t, fakedesklet.Opts{})
		c, env := hostCommon(t, srv)
		c.seams.reportWait = 50 * time.Millisecond
		holdHostLock(t, env.dir)

		require.NoError(t, runConnect(c, HostConnectCommand{}))

		assert.Nil(t, srv.HostState(), "only the running host reports")
		assert.Contains(t, stderr(c), "the running host has not reported this computer yet")
	})

	t.Run("the running host's report", func(t *testing.T) {
		t.Parallel()
		c, env := hostCommon(t, fakedesklet.New(t, fakedesklet.Opts{}))
		c.JSON = true
		holdHostLock(t, env.dir)
		require.NoError(t, env.dir.SaveStatus(hoststate.Status{Host: &hoststate.StatusHost{ID: "hst_old", Name: "Old"}}))
		runningHostSaves(t, &c, env.dir, func() (hoststate.Status, bool) {
			conn, err := env.dir.LoadConnection()
			return hoststate.Status{Host: &hoststate.StatusHost{ID: "hst_new", Name: "Mac"}}, err == nil && conn.Generation != ""
		})

		require.NoError(t, runConnect(c, HostConnectCommand{}))

		var got hostConnectView
		require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got))
		assert.Equal(t, &hoststate.StatusHost{ID: "hst_new", Name: "Mac"}, got.Host)
	})

	t.Run("the running host's protection", func(t *testing.T) {
		t.Parallel()
		c, env := hostCommon(t, fakedesklet.New(t, fakedesklet.Opts{}))
		c.seams.protection = evaluates(host.Evaluation{State: hoststate.ProtectionOn, Mechanism: "seatbelt"})
		holdHostLock(t, env.dir)
		runningHostSaves(t, &c, env.dir, func() (hoststate.Status, bool) {
			conn, err := env.dir.LoadConnection()
			return hoststate.Status{Host: &hoststate.StatusHost{ID: "hst_new", Name: "Mac"},
				Protection: &hoststate.Evaluation{State: hoststate.ProtectionOff, Reason: "Protection is off on this computer."},
			}, err == nil && conn.Generation != ""
		})

		require.NoError(t, runConnect(c, HostConnectCommand{}))

		assert.Contains(t, stdout(c), "not protected (Protection is off on this computer): see how to fix it")
		assert.Contains(t, stdout(c), "desklet host allow-unprotected")
		assert.NotContains(t, stdout(c), "--key")
	})
}

func TestHostConnectCommand_Execute_updateRequired(t *testing.T) {
	t.Parallel()
	const line = "warning: Update required: this computer runs desklet test; Desklet needs 99.0.0 or newer; " +
		"update desklet the way you installed it"

	t.Run("the direct report", func(t *testing.T) {
		t.Parallel()
		srv := fakedesklet.New(t, fakedesklet.Opts{HostMinVersion: "99.0.0"})
		c, env := hostCommon(t, srv)

		require.NoError(t, runConnect(c, HostConnectCommand{}))

		assert.Contains(t, stderr(c), line)
		_, err := env.dir.Store().Load()
		require.NoError(t, err, "the connection is kept for after the update")
	})

	t.Run("the running host's record", func(t *testing.T) {
		t.Parallel()
		c, env := hostCommon(t, fakedesklet.New(t, fakedesklet.Opts{}))
		holdHostLock(t, env.dir)
		require.NoError(t, env.dir.SaveStatus(hoststate.Status{
			UpdateRequired: &hoststate.Update{Version: "test", Minimum: "99.0.0", Generation: "old"}}))
		runningHostSaves(t, &c, env.dir, func() (hoststate.Status, bool) {
			conn, err := env.dir.LoadConnection()
			return hoststate.Status{UpdateRequired: &hoststate.Update{
				Version: "test", Minimum: "99.0.0", Generation: conn.Generation}}, err == nil && conn.Generation != ""
		})

		start := time.Now()
		require.NoError(t, runConnect(c, HostConnectCommand{}))

		assert.Less(t, time.Since(start), 30*time.Second, "connect stops waiting on the record")
		assert.Contains(t, stderr(c), line)
	})

	t.Run("a record of the old connection", func(t *testing.T) {
		t.Parallel()
		c, env := hostCommon(t, fakedesklet.New(t, fakedesklet.Opts{}))
		c.seams.reportWait = 100 * time.Millisecond
		holdHostLock(t, env.dir)
		require.NoError(t, env.dir.SaveStatus(hoststate.Status{
			UpdateRequired: &hoststate.Update{Version: "test", Minimum: "99.0.0", Generation: "old"}}))

		require.NoError(t, runConnect(c, HostConnectCommand{}))

		assert.NotContains(t, stderr(c), line)
		assert.Contains(t, stderr(c), "the running host has not reported this computer yet")
	})
}

func TestHostConnectCommand_confirmServer(t *testing.T) {
	t.Parallel()
	const current, login = "https://mine.example", "https://work.example"
	tests := []struct {
		name     string
		current  string
		srv      string
		terminal bool
		input    string
		err      string
	}{
		{name: "the login server", current: current, srv: login},
		{name: "change without a terminal", current: current, srv: "https://evil.example",
			err: "connecting this computer to https://evil.example replaces https://mine.example: " +
				"run `desklet host connect --server=https://evil.example` in a terminal"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := hostCommon(t, nil)
			c.Stdin = strings.NewReader(tc.input)
			require.NoError(t, credentials.NewStore(c.ConfigDir).Save(credentials.Credentials{Server: login,
				AccessToken: "at", RefreshToken: "rt", ExpiresAt: time.Now().Add(time.Hour)}))
			c.seams.terminal = func() bool { return tc.terminal }
			cmd := &HostConnectCommand{}
			cmd.SetCommon(c)

			err := cmd.confirmServer(tc.srv, tc.current)
			if tc.err != "" {
				require.EqualError(t, err, tc.err)
				return
			}
			require.NoError(t, err)
		})
	}
}
