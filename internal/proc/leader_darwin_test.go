package proc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

const sameSandboxSignals = `(version 1)(allow default)(deny signal)(allow signal (target same-sandbox))`

// the writer leaves the agent's tree and group, so only the supervisor can reach it
func startSupervised(t *testing.T) (p *Process, size func() int64) {
	t.Helper()
	p, out := startSupervisedAs(t, "agent")
	size = func() int64 {
		st, err := os.Stat(out)
		if err != nil {
			return 0
		}
		return st.Size()
	}
	require.Eventually(t, func() bool { return size() > 0 }, lifetime/2, 10*time.Millisecond)
	return p, size
}

// a process started after its pid file was written holds a reused pid
func killPIDFile(path string) {
	fi, err := os.Stat(path)
	if err != nil {
		return
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(string(b))
	if err != nil {
		return
	}
	if start, err := Identity(pid); err == nil && start <= uint64(fi.ModTime().UnixMicro()) {
		_ = unix.Kill(pid, unix.SIGKILL)
	}
}

func startSupervisedAs(t *testing.T, agent string) (p *Process, out string) {
	t.Helper()
	if _, err := exec.LookPath("sandbox-exec"); err != nil {
		t.Skip("sandbox-exec is not available")
	}

	out = filepath.Join(t.TempDir(), "out")
	cmd := exec.Command("sandbox-exec", "-p", sameSandboxSignals, os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), roleEnv+"=supervisor", agentEnv+"="+agent, outEnv+"="+out,
		"GORACE=atexit_sleep_ms=0")

	p, err := StartWith(cmd, StartOpts{Session: true, Leader: true})
	require.NoError(t, err)
	go p.Wait() //nolint:errcheck // reaps the supervisor

	t.Cleanup(func() {
		p.list = procs
		_ = p.Stop(0)
		killPIDFile(out + ".pid")
	})
	return p, out
}

func assertStill(t *testing.T, size func() int64, msg string) {
	t.Helper()
	before := size()
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, before, size(), msg)
}

func TestRunLeader_refusesOutsideSandbox(t *testing.T) {
	cmd := exec.Command("/usr/bin/true")
	r, w, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = r.Close(), w.Close() })

	_, err = RunLeader(context.Background(), r, w, cmd)
	require.ErrorContains(t, err, "runs only inside a sandbox")
	assert.Nil(t, cmd.Process)
}

func TestUnderSeatbelt(t *testing.T) {
	assert.False(t, underSeatbelt(1), "an orphan adopted by launchd, which refuses signals outside Seatbelt too")
}

func TestMembers(t *testing.T) {
	child := exec.Command("sleep", "30")
	require.NoError(t, child.Start())
	t.Cleanup(func() { _, _ = child.Process.Kill(), child.Wait() })

	ps, err := members()
	require.NoError(t, err)
	pids := make([]int, 0, len(ps))
	for _, p := range ps {
		pids = append(pids, p.pid)
	}
	assert.Contains(t, pids, child.Process.Pid)
	assert.NotContains(t, pids, os.Getppid(), "a process older than the supervisor is never a member")
}

func TestProcess_FreezeLeader(t *testing.T) {
	p, size := startSupervised(t)

	members, err := p.Freeze()
	require.NoError(t, err)
	assert.NotEmpty(t, members)
	assertStill(t, size, "a detached process keeps writing while the run is frozen")

	require.NoError(t, p.Thaw())
	frozen := size()
	require.Eventually(t, func() bool { return size() > frozen }, lifetime/2, 10*time.Millisecond)

	require.NoError(t, p.Stop(time.Second))
	assert.True(t, p.Contained())
	assertStill(t, size, "a detached process outlives the stop")
}

func TestProcess_LeaderGone(t *testing.T) {
	p, _ := startSupervised(t)

	require.NoError(t, unix.Kill(p.Record().PID, unix.SIGKILL))

	_, err := p.Freeze()
	require.ErrorIs(t, err, ErrUncontained)
	assert.False(t, p.Contained())
	require.ErrorIs(t, p.Stop(0), ErrUncontained)
}

func TestProcess_StopLeaderListingFails(t *testing.T) {
	p, size := startSupervised(t)

	p.list = func() ([]info, error) { return nil, unix.EMFILE }
	require.ErrorIs(t, p.Stop(0), ErrUncontained)
	assertStill(t, size, "the supervisor still stops the run when the host cannot list it")
}

func TestProcess_StopLeaderGrace(t *testing.T) {
	p, out := startSupervisedAs(t, "graceful")
	require.Eventually(t, func() bool {
		_, err := os.Stat(out)
		return err == nil
	}, lifetime/2, 10*time.Millisecond)

	require.NoError(t, p.Stop(3*time.Second))
	assert.FileExists(t, out+".done", "an agent that ends on its own within the grace period is not killed first")
}
