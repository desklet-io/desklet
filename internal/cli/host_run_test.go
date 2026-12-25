package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/acp/acptest"
	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
)

const hostRunWait = 2 * time.Minute

func hostRunSetup(t *testing.T, program string) (Common, hostEnv, *fakedesklet.Server) {
	t.Helper()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	c, env := hostCommon(t, nil)
	c.seams.specs = []runtimes.Spec{{
		ID: "fake", Name: "Fake agent", Program: program, VersionArgs: []string{"--version"},
		NativeArgs: []string{}, HomeEnv: "FAKE_ACP_HOME",
		SignedIn: func(context.Context, runtimes.Run, string) bool { return true },
	}}

	connectHost(t, srv, env.dir)
	_, err := env.dir.NewConnection()
	require.NoError(t, err)
	_, err = env.dir.UpdateConfig(t.Context(), func(cfg *hoststate.Config) error {
		now := time.Now()
		cfg.Name, cfg.UnprotectedAllowedAt = "Mac", &now
		cfg.Folders = []hoststate.Folder{{Path: t.TempDir(), Label: "work"}}
		return nil
	})
	require.NoError(t, err)
	return c, env, srv
}

func startHostRun(t *testing.T, c Common, cmd *HostRunCommand) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	c.Ctx = ctx
	done := make(chan error, 1)
	go func() { done <- runCmd(c, cmd) }()

	return func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(hostRunWait):
			t.Fatal("the host did not stop")
			return nil
		}
	}
}

func TestHostRunCommand_Execute(t *testing.T) {
	t.Parallel()
	c, env, srv := hostRunSetup(t, acptest.Build(t))
	errOut := &syncBuffer{}
	c.Stderr = errOut

	stop := startHostRun(t, c, &HostRunCommand{MaxRuns: 2})
	require.Eventually(t, func() bool { return srv.HostState() != nil }, hostRunWait, 20*time.Millisecond)
	run := srv.StartRun(fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Work", Instruction: "#fake say done"},
		Agent: fakedesklet.StartAgent{Runtime: "fake"}})
	require.Eventually(t, func() bool { return srv.Run(run).State == fakedesklet.RunFinished }, hostRunWait,
		20*time.Millisecond)

	require.NoError(t, stop(), "a signal ends the host with exit 0")
	assert.Empty(t, stdout(c))
	assert.Contains(t, errOut.String(), "desklet host started")
	log, err := os.ReadFile(env.dir.LogPath())
	require.NoError(t, err)
	assert.Contains(t, string(log), "desklet host started")
}

func TestHostRunCommand_Execute_service(t *testing.T) {
	agent := acptest.Build(t)
	c, env, srv := hostRunSetup(t, filepath.Base(agent))
	t.Setenv("PATH", t.TempDir())
	require.NoError(t, env.dir.SaveService(hoststate.Service{Path: filepath.Dir(agent)}))

	stop := startHostRun(t, c, &HostRunCommand{MaxRuns: 1, Service: true})
	require.Eventually(t, func() bool {
		st := srv.HostState()
		return st != nil && len(st.Runtimes) == 1
	}, hostRunWait, 20*time.Millisecond, "the agent is found only on the PATH that install recorded")

	require.NoError(t, stop())
	assert.Empty(t, stderr(c), "the service logs only to host.log")
	log, err := os.ReadFile(env.dir.LogPath())
	require.NoError(t, err)
	assert.Contains(t, string(log), "desklet host started")
}

func TestHostRunCommand_Execute_locked(t *testing.T) {
	t.Parallel()
	c, env := hostCommon(t, nil)
	require.NoError(t, env.dir.SaveStatus(hoststate.Status{PID: 4242}))
	holdHostLock(t, env.dir)

	code := run(&c, []string{"host", "run", "--host-dir", env.dir.Root()})
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr(c), "the host is already running (pid 4242)")

	c.Stderr = &bytes.Buffer{}
	assert.Equal(t, 2, run(&c, []string{"host", "--host-dir", env.dir.Root(), "run", "--max-runs", "21"}))
}
