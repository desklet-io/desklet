package proc

import (
	"bufio"
	"cmp"
	"context"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	roleEnv     = "PROC_TEST_ROLE"
	childrenEnv = "PROC_TEST_CHILDREN"
	exitEnv     = "PROC_TEST_EXIT"
	outEnv      = "PROC_TEST_OUT"
	agentEnv    = "PROC_TEST_AGENT"
	lifetime    = 30 * time.Second
)

func TestMain(m *testing.M) {
	switch os.Getenv(roleEnv) {
	case "leader":
		runLeader()
	case "supervisor":
		// the same signal context as the CLI that runs the supervisor
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		agent := cmp.Or(os.Getenv(agentEnv), "agent")
		code, _ := RunLeader(ctx, os.NewFile(3, "control"), os.NewFile(4, "reply"), self(agent))
		stop()
		os.Exit(code)
	case "graceful":
		runGraceful()
	case "limited":
		LimitRun()
		_ = self("report").Run()
		os.Exit(0)
	case "report":
		writeLimits()
	case "agent":
		_ = self("forker").Run()
		time.Sleep(lifetime)
		os.Exit(0)
	case "forker":
		cmd := self("writer")
		newSession(cmd)
		_ = cmd.Start()
		os.Exit(0)
	case "writer":
		runWriter()
	case "sleeper":
		signal.Ignore(syscall.SIGTERM)
		_, _ = os.Stdout.WriteString("ready\n")
		time.Sleep(lifetime)
		os.Exit(0)
	}

	os.Exit(m.Run())
}

func self(role string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), roleEnv+"="+role, "GORACE=atexit_sleep_ms=0")
	return cmd
}

func runWriter() {
	out := os.Getenv(outEnv)
	_ = os.WriteFile(out+".pid", []byte(strconv.Itoa(os.Getpid())), 0o600)
	for deadline := time.Now().Add(lifetime); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		f, err := os.OpenFile(out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = f.WriteString("x")
			_ = f.Close()
		}
	}
	os.Exit(0)
}

func runGraceful() {
	terms := make(chan os.Signal, 1)
	signal.Notify(terms, syscall.SIGTERM)
	out := os.Getenv(outEnv)
	_ = os.WriteFile(out, []byte("ready"), 0o600)
	select {
	case <-terms:
	case <-time.After(lifetime):
	}
	time.Sleep(200 * time.Millisecond)
	_ = os.WriteFile(out+".done", nil, 0o600)
	os.Exit(0)
}

func runLeader() {
	kinds := strings.Fields(os.Getenv(childrenEnv))
	pids := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), roleEnv+"=sleeper")
		if kind == "session" {
			newSession(cmd)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			os.Exit(2)
		}
		if err := cmd.Start(); err != nil {
			os.Exit(2)
		}
		if _, err := bufio.NewReader(out).ReadString('\n'); err != nil {
			os.Exit(2)
		}
		pids = append(pids, strconv.Itoa(cmd.Process.Pid))
	}

	_, _ = os.Stdout.WriteString(strings.Join(pids, " ") + "\n")
	if os.Getenv(exitEnv) == "1" {
		os.Exit(0)
	}
	time.Sleep(lifetime)
	os.Exit(0)
}

type ident struct {
	pid   int
	start uint64
}

func startLeader(t *testing.T, children string, exit bool) (*Process, []ident) {
	t.Helper()

	cmd := exec.Command(os.Args[0])
	// the race runtime of each child otherwise sleeps a second at exit
	cmd.Env = append(os.Environ(), roleEnv+"=leader", childrenEnv+"="+children, "GORACE=atexit_sleep_ms=0")
	if exit {
		cmd.Env = append(cmd.Env, exitEnv+"=1")
	}
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)

	p, err := Start(cmd)
	require.NoError(t, err)

	line, err := bufio.NewReader(out).ReadString('\n')
	require.NoError(t, err)

	fields := strings.Fields(line)
	kids := make([]ident, 0, len(fields))
	for _, f := range fields {
		pid, err := strconv.Atoi(f)
		require.NoError(t, err)
		start, err := Identity(pid)
		require.NoError(t, err)
		kids = append(kids, ident{pid: pid, start: start})
	}

	t.Cleanup(func() {
		_ = p.Stop(0)
		for _, k := range kids {
			kill(k)
		}
		_ = p.Wait()
	})
	return p, kids
}

func requireGone(t *testing.T, ps ...ident) {
	t.Helper()
	for _, p := range ps {
		assert.Eventually(t, func() bool { return !running(p) }, lifetime/2, 10*time.Millisecond, "pid %d", p.pid)
	}
}

func TestProcess_Stop(t *testing.T) {
	p, kids := startLeader(t, "group session", false)
	require.Len(t, kids, 2)

	require.NoError(t, p.Stop(200*time.Millisecond))

	requireGone(t, append(kids, ident{pid: p.Record().PID, start: p.Record().Start})...)
}

func TestReap(t *testing.T) {
	t.Run("wrong start time kills nothing", func(t *testing.T) {
		p, kids := startLeader(t, "group", false)
		rec := p.Record()
		rec.Start++

		killed, err := Reap(rec)
		require.NoError(t, err)
		assert.Zero(t, killed)
		assert.True(t, running(ident{pid: p.Record().PID, start: p.Record().Start}))
		assert.True(t, running(kids[0]))
	})

	t.Run("leftover group member after the leader exited", func(t *testing.T) {
		if !hasGroups {
			t.Skip("the job object, not a group, outlives the leader here")
		}
		p, kids := startLeader(t, "group", true)
		_ = p.Wait()
		require.True(t, running(kids[0]))

		killed, err := Reap(p.Record())
		require.NoError(t, err)
		assert.Equal(t, 1, killed)
		requireGone(t, kids[0])
	})

	t.Run("a record from before a restart kills nothing", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("a creation time names one process across restarts there")
		}
		p, kids := startLeader(t, "group", false)
		rec := p.Record()
		require.NotEmpty(t, rec.Boot)
		rec.Boot = "an earlier boot"

		killed, err := Reap(rec)
		require.NoError(t, err)
		assert.Zero(t, killed)
		assert.True(t, running(ident{pid: p.Record().PID, start: p.Record().Start}))
		assert.True(t, running(kids[0]))
	})

	t.Run("finished process answers 0", func(t *testing.T) {
		p, _ := startLeader(t, "", true)
		_ = p.Wait()

		killed, err := Reap(p.Record())
		require.NoError(t, err)
		assert.Zero(t, killed)
	})
}
