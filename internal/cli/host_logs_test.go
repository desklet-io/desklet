package cli

import (
	"bytes"
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/hoststate"
)

func TestHostLogsCommand_Execute(t *testing.T) {
	t.Parallel()
	c, env := hostCommon(t, nil)
	require.NoError(t, os.WriteFile(env.dir.LogPath(), []byte("one\ntwo\nthree\nfour\n"), 0o600))
	runLog, err := env.dir.RunLogPath("run_1")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(runLog, []byte("agent started\nagent done\n"), 0o600))
	escLog, err := env.dir.RunLogPath("run_3")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(escLog, []byte("ok\x1b]52;c;ZWNobwo=\x07done\n"), 0o600))

	tests := []struct {
		name string
		cmd  HostLogsCommand
		json bool
		out  string
		err  string
	}{
		{name: "last lines", cmd: HostLogsCommand{Lines: 2}, out: "three\nfour\n"},
		{name: "more lines than the log", cmd: HostLogsCommand{Lines: 100}, out: "one\ntwo\nthree\nfour\n"},
		{name: "a run", cmd: HostLogsCommand{Lines: 1, Run: "run_1"}, out: "agent done\n"},
		{name: "a run log with terminal escapes", cmd: HostLogsCommand{Lines: 1, Run: "run_3"}, out: "ok]52;c;ZWNobwo=done\n"},
		{name: "terminal escapes in json mode", cmd: HostLogsCommand{Lines: 1, Run: "run_3"}, json: true,
			out: "ok]52;c;ZWNobwo=done\n"},
		{name: "a run without a log", cmd: HostLogsCommand{Lines: 1, Run: "run_2"}, err: "no log for run_2"},
		{name: "a bad run id", cmd: HostLogsCommand{Lines: 1, Run: "../config"}, err: `invalid run id "../config"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tcc := c
			tcc.Stdout, tcc.JSON = &bytes.Buffer{}, tc.json
			err := runCmd(tcc, &tc.cmd)
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.out, stdout(tcc))
		})
	}

	t.Run("no host log yet", func(t *testing.T) {
		empty, _ := hostCommon(t, nil)
		require.NoError(t, runCmd(empty, &HostLogsCommand{Lines: 10}))
		assert.Empty(t, stdout(empty))
		assert.Equal(t, "no host log yet\n", stderr(empty))
	})
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestHostLogsCommand_Execute_follow(t *testing.T) {
	t.Parallel()
	c, env := hostCommon(t, nil)
	w := hoststate.NewLogWriter(env.dir.LogPath(), 12, 3)
	t.Cleanup(func() { _ = w.Close() })
	_, err := w.Write([]byte("old\nkept\n"))
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	out := &syncBuffer{}
	c.Ctx, c.Stdout = ctx, out
	done := make(chan error, 1)
	go func() { done <- runCmd(c, &HostLogsCommand{Follow: true, Lines: 1}) }()

	require.Eventually(t, func() bool { return out.String() == "kept\n" }, time.Minute, 5*time.Millisecond)
	for _, line := range []struct{ in, want string }{
		{"a\n", "a\n"}, {"rotated\n", "rotated\n"}, {"b\n", "b\n"}, {"rotated again\n", "rotated again\n"},
		{"x\x1b[2Jy\n", "x[2Jy\n"},
	} {
		_, err := w.Write([]byte(line.in))
		require.NoError(t, err)
		require.Eventually(t, func() bool { return strings.HasSuffix(out.String(), line.want) }, time.Minute,
			5*time.Millisecond, "every line printed once, across rotations")
	}
	cancel()
	require.NoError(t, <-done)
	assert.Equal(t, "kept\na\nrotated\nb\nrotated again\nx[2Jy\n", out.String())
}
