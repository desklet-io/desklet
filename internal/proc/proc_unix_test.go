//go:build linux || darwin

package proc

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

const hasGroups = true

func newSession(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func running(p ident) bool {
	return alive(info{pid: p.pid, start: p.start})
}

func kill(p ident) {
	if running(p) {
		_ = unix.Kill(p.pid, unix.SIGKILL)
	}
}

func writeLimits() {
	var lim unix.Rlimit
	_ = unix.Getrlimit(unix.RLIMIT_NPROC, &lim)
	prio, _ := unix.Getpriority(unix.PRIO_PROCESS, 0)
	if runtime.GOOS == "linux" {
		prio = 20 - prio
	}
	_ = os.WriteFile(os.Getenv(outEnv), fmt.Appendf(nil, "%d %d", lim.Cur, prio), 0o600)
	os.Exit(0)
}

func TestLimitRun(t *testing.T) {
	var lim unix.Rlimit
	require.NoError(t, unix.Getrlimit(unix.RLIMIT_NPROC, &lim))
	slots := processSlots(lim.Max)
	require.Greater(t, slots, uint64(2*minProcSpare), "too few process slots to cap here")

	out := filepath.Join(t.TempDir(), "limits")
	cmd := self("limited")
	cmd.Env = append(cmd.Env, outEnv+"="+out)
	p, err := Start(cmd)
	require.NoError(t, err)
	require.NoError(t, p.Wait())

	data, err := os.ReadFile(out)
	require.NoError(t, err)
	var nproc uint64
	var nice int
	_, err = fmt.Sscanf(string(data), "%d %d", &nproc, &nice)
	require.NoError(t, err)
	assert.LessOrEqual(t, nproc, slots-slots/4, "the person keeps a quarter of their process slots")
	assert.Equal(t, runNice, nice, "a child the run starts later inherits the lower priority")
}

func TestIdentity_zombie(t *testing.T) {
	cmd := exec.Command("true")
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Wait() })

	require.Eventually(t, func() bool {
		p, err := lookup(cmd.Process.Pid)
		return err == nil && p.zombie
	}, lifetime/2, 10*time.Millisecond)

	_, err := Identity(cmd.Process.Pid)
	assert.ErrorIs(t, err, errGone)
}

func TestProcess_StopWrapper(t *testing.T) {
	inner := `trap 'echo done > "$0"; exit 0' TERM; : > "$0.ready"; ` +
		`i=0; while [ $i -lt 300 ]; do (trap '' TERM; sleep 0.2); i=$((i+1)); done`
	leader := `sh -c "$0" "$1" & c=$!; trap 'kill -9 $c; exit 0' TERM; wait $c`

	tests := []struct {
		name     string
		wrapper  bool
		graceful bool
	}{
		{name: "a plain leader is asked first and kills the agent", wrapper: false, graceful: false},
		{name: "a wrapper is spared, so the agent ends on its own", wrapper: true, graceful: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			canary := filepath.Join(t.TempDir(), "canary")
			p, err := StartWith(exec.Command("sh", "-c", leader, inner, canary), StartOpts{Session: true, Wrapper: tc.wrapper})
			require.NoError(t, err)
			t.Cleanup(func() { _ = p.Stop(0) })
			go p.Wait() //nolint:errcheck // reaps the leader

			require.Eventually(t, func() bool {
				_, err := os.Stat(canary + ".ready")
				return err == nil
			}, lifetime/2, 10*time.Millisecond)

			require.NoError(t, p.Stop(3*time.Second))
			_, err = os.Stat(canary)
			assert.Equal(t, tc.graceful, err == nil)
		})
	}
}

func TestProcess_Freeze(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	script := `setsid sh -c 'i=0; while [ $i -lt 6000 ]; do echo x >> "$0"; sleep 0.01; i=$((i+1)); done' "$0" & wait`
	if _, err := exec.LookPath("setsid"); err != nil {
		script = `sh -c 'i=0; while [ $i -lt 6000 ]; do echo x >> "$0"; sleep 0.01; i=$((i+1)); done' "$0" & wait`
	}
	p, err := StartWith(exec.Command("sh", "-c", script, out), StartOpts{Session: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = p.Stop(0) })
	go p.Wait() //nolint:errcheck // reaps the leader

	size := func() int64 {
		st, err := os.Stat(out)
		if err != nil {
			return 0
		}
		return st.Size()
	}
	require.Eventually(t, func() bool { return size() > 0 }, lifetime/2, 10*time.Millisecond)

	members, err := p.Freeze()
	require.NoError(t, err)
	assert.Contains(t, members, Member{PID: p.Record().PID, Start: p.Record().Start})
	frozen := size()
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, frozen, size(), "no write lands while the tree is frozen")

	require.NoError(t, p.Thaw())
	require.Eventually(t, func() bool { return size() > frozen }, lifetime/2, 10*time.Millisecond)
}

func TestProcess_Freeze_lateChildren(t *testing.T) {
	p, err := StartWith(exec.Command("sh", "-c", "sh -c 'sleep 30 & wait' & wait"), StartOpts{Session: true})
	require.NoError(t, err)
	t.Cleanup(func() {
		p.list = procs
		_ = p.Stop(0)
	})
	go p.Wait() //nolint:errcheck // reaps the leader

	var chain []info
	require.Eventually(t, func() bool {
		chain, err = collect(p.rec, procs)
		return err == nil && len(chain) == 3
	}, lifetime/2, 10*time.Millisecond)

	calls := 0
	p.list = func() ([]info, error) {
		calls++
		late := chain[min(calls, len(chain)):]
		all, err := procs()
		return slices.DeleteFunc(all, func(i info) bool {
			return slices.ContainsFunc(late, func(l info) bool { return l.pid == i.pid })
		}), err
	}

	members, err := p.Freeze()
	require.NoError(t, err)
	assert.Len(t, members, 3, "a process forked just before its parent stopped is frozen too")
	assert.False(t, slices.ContainsFunc(chain, unstopped))
}

func TestProcess_listingFails(t *testing.T) {
	tests := []struct {
		name string
		op   func(p *Process) error
	}{
		{name: "stop", op: func(p *Process) error { return p.Stop(0) }},
		{name: "freeze", op: func(p *Process) error { _, err := p.Freeze(); return err }},
		{name: "thaw", op: func(p *Process) error { return p.Thaw() }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := StartWith(exec.Command("sleep", "30"), StartOpts{Session: true})
			require.NoError(t, err)
			go p.Wait() //nolint:errcheck // reaps the process
			t.Cleanup(func() {
				p.list = procs
				_ = p.Stop(0)
			})

			p.list = func() ([]info, error) { return nil, unix.EMFILE }
			err = tc.op(p)
			require.ErrorIs(t, err, ErrUncontained, "a run that could not be listed was not acted on")
			assert.ErrorIs(t, err, unix.EMFILE)
		})
	}
}

func TestReap_frozenMembers(t *testing.T) {
	tests := []struct {
		name   string
		shift  uint64
		killed int
	}{
		{name: "a stopped process outside the tree and the group is killed", killed: 1},
		{name: "a reused pid is spared", shift: 1, killed: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, kids := startLeader(t, "session", true)
			_ = p.Wait()
			require.True(t, running(kids[0]))
			require.NoError(t, unix.Kill(kids[0].pid, unix.SIGSTOP))

			rec := p.Record()
			rec.Frozen = []Member{{PID: kids[0].pid, Start: kids[0].start + tc.shift}}
			killed, err := Reap(rec)
			require.NoError(t, err)
			assert.Equal(t, tc.killed, killed)
			if tc.killed > 0 {
				requireGone(t, kids[0])
			} else {
				assert.True(t, running(kids[0]))
			}
		})
	}
}
