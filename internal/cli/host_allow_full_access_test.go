package cli

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/fakedesklet"
)

func TestHostAllowFullAccessCommand_Execute(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		cmd      HostAllowFullAccessCommand
		before   bool
		input    string
		terminal bool
		allowed  bool
		asked    bool
		err      string
	}{
		{name: "yes typed", input: "yes\n", terminal: true, allowed: true, asked: true},
		{name: "--yes", cmd: HostAllowFullAccessCommand{Yes: true}, allowed: true, asked: true},
		{name: "something else typed", input: "sure\n", terminal: true, asked: true, err: "not allowed: type yes to allow"},
		{name: "no terminal", err: "desklet host allow-full-access --yes"},
		{name: "already allowed asks nothing", before: true, allowed: true},
		{name: "taken back", cmd: HostAllowFullAccessCommand{Off: true}, before: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, env := hostCommon(t, nil)
			c.Stdin = strings.NewReader(tc.input)
			c.seams.terminal = func() bool { return tc.terminal }
			if tc.before {
				_, err := c.setFullAccess(env.dir, true)
				require.NoError(t, err)
			}
			before, err := env.dir.LoadConfig()
			require.NoError(t, err)

			cmd := tc.cmd
			err = runCmd(c, &cmd)

			if tc.err == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.err)
			}
			cfg, err := env.dir.LoadConfig()
			require.NoError(t, err)
			assert.Equal(t, tc.allowed, cfg.FullAccessAllowedAt != nil)
			assert.Nil(t, cfg.UnprotectedAllowedAt, "the two permissions never stand in for each other")
			if tc.before && tc.allowed {
				assert.Equal(t, before.FullAccessAllowedAt, cfg.FullAccessAllowedAt)
			}
			for _, reach := range []string{"any file you can", "model keys and sign-ins", "Desklet's own settings"} {
				assert.Equal(t, tc.asked, strings.Contains(stderr(c), reach), reach)
			}
		})
	}
}

func TestSetupCommand_Execute_fullAccess(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, input string
		allowed     bool
	}{
		{name: "allowed, then the program's own sign-in", input: "yes\n", allowed: true},
		{name: "refused", input: "no\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := protectedRuntime(t, "http://127.0.0.1:1")
			c, env, login := setupCommon(t, fakedesklet.New(t, fakedesklet.Opts{}), spec)
			c.Stdin = strings.NewReader(tc.input)

			err := runCmd(c, &SetupCommand{Args: SetupArgs{Program: spec.ID}, FullAccess: true})

			cfg, cerr := env.dir.LoadConfig()
			require.NoError(t, cerr)
			assert.Equal(t, tc.allowed, cfg.FullAccessAllowedAt != nil)
			assert.Equal(t, tc.allowed, login.enabled)
			assert.Equal(t, tc.allowed, strings.Contains(stderr(c), "login args:"))
			if tc.allowed {
				require.NoError(t, err)
				assert.NotContains(t, stderr(c), "How do you pay")
				return
			}
			require.ErrorContains(t, err, "setup stopped: nothing was changed")
			_, err = env.dir.Store().Load()
			require.ErrorIs(t, err, credentials.ErrNotLoggedIn)
		})
	}
}

func TestSetupCommand_Execute_fullAccessNeedsConnection(t *testing.T) {
	t.Parallel()
	spec := protectedRuntime(t, "http://127.0.0.1:1")
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	c, env, _ := setupCommon(t, srv, spec)
	require.NoError(t, runConnect(c, HostConnectCommand{Name: "Studio"}))
	srv.DisconnectHost()
	srv.Deny()
	c.Stdin = strings.NewReader("yes\n")

	err := runCmd(c, &SetupCommand{Args: SetupArgs{Program: spec.ID}, FullAccess: true})

	require.ErrorContains(t, err, "the request was denied")
	cfg, err := env.dir.LoadConfig()
	require.NoError(t, err)
	assert.Nil(t, cfg.FullAccessAllowedAt, "a failed connect leaves the previous connection without the new permission")
	_, err = env.dir.Store().Load()
	require.NoError(t, err, "the previous connection is still saved")
}

func TestSetupCommand_Execute_fullAccessTakenBackMeanwhile(t *testing.T) {
	t.Parallel()
	spec := protectedRuntime(t, "http://127.0.0.1:1")
	c, env, _ := setupCommon(t, fakedesklet.New(t, fakedesklet.Opts{}), spec)
	_, err := c.setFullAccess(env.dir, true)
	require.NoError(t, err)
	var takenBack bool
	c.seams.openURL = func(string) error {
		_, err := c.setFullAccess(env.dir, false)
		takenBack = err == nil
		return err
	}

	require.NoError(t, runCmd(c, &SetupCommand{Args: SetupArgs{Program: spec.ID}, FullAccess: true}))

	require.True(t, takenBack)
	cfg, err := env.dir.LoadConfig()
	require.NoError(t, err)
	assert.Nil(t, cfg.FullAccessAllowedAt, "setup never gives back a permission it did not ask for")
}
