package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHostAllowUnprotectedCommand_Execute(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		cmd      HostAllowUnprotectedCommand
		input    string
		terminal bool
		allowed  bool
		err      string
	}{
		{name: "--yes", cmd: HostAllowUnprotectedCommand{Yes: true}, allowed: true},
		{name: "something else typed", input: "sure\n", terminal: true, err: "not allowed: type yes to allow"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, env := hostCommon(t, nil)
			c.JSON = true
			c.Stdin = strings.NewReader(tc.input)
			cmd := tc.cmd
			c.seams.terminal = func() bool { return tc.terminal }

			err := runCmd(c, &cmd)
			cfg, cerr := env.dir.LoadConfig()
			require.NoError(t, cerr)
			if tc.err != "" {
				require.EqualError(t, err, tc.err)
				assert.Nil(t, cfg.UnprotectedAllowedAt)
				assert.Empty(t, stdout(c))
				return
			}

			require.NoError(t, err)
			require.NotNil(t, cfg.UnprotectedAllowedAt)
			assert.Contains(t, stderr(c), "will run without protection (no sandbox here): they can read and change any "+
				"file your user can")
			var got allowView
			require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got))
			assert.True(t, got.Allowed)
			assert.WithinDuration(t, time.Now(), *got.At, time.Minute)
		})
	}
}

func TestHostAllowUnprotectedCommand_Execute_noTerminal(t *testing.T) {
	t.Parallel()
	c, env := hostCommon(t, nil)

	code := run(&c, []string{"host", "--host-dir", env.dir.Root(), "allow-unprotected"})

	assert.Equal(t, 2, code)
	assert.Contains(t, stderr(c), "desklet host allow-unprotected --yes")
	cfg, err := env.dir.LoadConfig()
	require.NoError(t, err)
	assert.Nil(t, cfg.UnprotectedAllowedAt)
}

func TestHostAllowUnprotectedCommand_Execute_off(t *testing.T) {
	t.Parallel()
	c, env := hostCommon(t, nil)
	require.NoError(t, runCmd(c, &HostAllowUnprotectedCommand{Yes: true}))
	first, err := env.dir.LoadConfig()
	require.NoError(t, err)

	again, _ := hostCommon(t, nil)
	again.HostDir = env.dir.Root()
	again.seams.terminal = func() bool { return false }
	require.NoError(t, runCmd(again, &HostAllowUnprotectedCommand{}))
	cfg, err := env.dir.LoadConfig()
	require.NoError(t, err)
	assert.Equal(t, first.UnprotectedAllowedAt, cfg.UnprotectedAllowedAt, "an allowed switch asks nothing and keeps its time")

	off, _ := hostCommon(t, nil)
	off.HostDir = env.dir.Root()
	require.NoError(t, runCmd(off, &HostAllowUnprotectedCommand{Off: true}))
	cfg, err = env.dir.LoadConfig()
	require.NoError(t, err)
	assert.Nil(t, cfg.UnprotectedAllowedAt)
	assert.Equal(t, "Not allowed: unprotected agents on this computer will not start until you run "+
		"`desklet host allow-unprotected`.\n",
		stdout(off))
}
