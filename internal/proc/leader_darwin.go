package proc

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const leaderWait = time.Second

func RunLeader(ctx context.Context, control, reply *os.File, cmd *exec.Cmd) (int, error) {
	if !underSeatbelt(os.Getppid()) {
		return 1, errors.New("sandbox-init: the supervisor runs only inside a sandbox")
	}
	unix.CloseOnExec(int(control.Fd()))
	unix.CloseOnExec(int(reply.Fd()))

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(signals)

	if err := cmd.Start(); err != nil {
		return 1, fmt.Errorf("sandbox-init: start %s: %w", cmd.Path, err)
	}

	l := &leaderSide{reply: reply}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case sig := <-signals:
				_ = cmd.Process.Signal(sig)
			case <-ctx.Done():
				l.killAll()
				return
			case <-done:
				return
			}
		}
	}()
	go l.serve(control)

	err := cmd.Wait()
	close(done)

	code, err := exitCode(cmd, err)
	l.killAll()
	l.write(fmt.Sprintf("exit %d", code))
	return code, err
}

type leaderSide struct {
	mu    sync.Mutex
	reply io.Writer
}

func (l *leaderSide) write(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = io.WriteString(l.reply, line+"\n")
}

func (l *leaderSide) serve(control io.Reader) {
	sc := bufio.NewScanner(control)
	for sc.Scan() {
		switch sc.Text() {
		case "stop":
			ps, err := stopAll()
			if err != nil {
				l.write("error " + err.Error())
				continue
			}
			l.write(membersLine(ps))
		case "cont":
			l.answer(signalAll(unix.SIGCONT))
		case "term":
			l.answer(signalAll(unix.SIGTERM))
		case "kill":
			l.killAll()
		}
	}
	l.killAll()
}

func (l *leaderSide) answer(err error) {
	if err != nil {
		l.write("error " + err.Error())
		return
	}
	l.write("ok")
}

// kill(-1) in POSIX mode signals the caller too, so each member is signaled on its own
func signalAll(sig unix.Signal) error {
	ps, err := members()
	if err != nil {
		return err
	}
	for _, p := range ps {
		_ = unix.Kill(p.pid, sig)
	}
	return nil
}

// only a running member can fork, so the run is still once every member is stopped
func stopAll() ([]info, error) {
	deadline := time.Now().Add(leaderWait)
	for {
		ps, err := members()
		if err != nil {
			return nil, err
		}

		running := 0
		for _, p := range ps {
			if !p.stopped {
				running++
				_ = unix.Kill(p.pid, unix.SIGSTOP)
			}
		}
		if running == 0 {
			return ps, nil
		}
		if !time.Now().Before(deadline) {
			return ps, fmt.Errorf("%d processes still running", running)
		}
		time.Sleep(pollEvery)
	}
}

func (l *leaderSide) killAll() {
	// a stopped process cannot fork, so a forking tree cannot refill what the kills free
	_, _ = stopAll()

	deadline := time.Now().Add(leaderWait)
	for {
		left, err := members()
		if err != nil {
			l.write("error " + err.Error())
			return
		}
		if len(left) == 0 || !time.Now().Before(deadline) {
			l.write(fmt.Sprintf("left %d", len(left)))
			return
		}

		for _, p := range left {
			_ = unix.Kill(p.pid, unix.SIGKILL)
		}
		time.Sleep(pollEvery)
	}
}

// launchd and another user's processes refuse a signal outside Seatbelt too, so only a same-user parent proves it
func underSeatbelt(ppid int) bool {
	if ppid <= 1 {
		return false
	}
	k, err := unix.SysctlKinfoProc("kern.proc.pid", ppid)
	if err != nil || int(k.Proc.P_pid) != ppid || int(k.Eproc.Ucred.Uid) != os.Geteuid() {
		return false
	}
	return errors.Is(unix.Kill(ppid, 0), unix.EPERM)
}

// inside Seatbelt only the run's own processes accept a signal from the leader
func members() ([]info, error) {
	table, err := procs()
	if err != nil {
		return nil, fmt.Errorf("list processes: %w", err)
	}

	self := os.Getpid()
	i := slices.IndexFunc(table, func(p info) bool { return p.pid == self })
	if i < 0 {
		return nil, errors.New("list processes: the supervisor is not listed")
	}
	since := table[i].start

	var out []info
	for _, p := range table {
		// every member starts after the supervisor, so nothing older is ever signaled
		if p.pid == self || p.pid <= 1 || p.zombie || p.start < since {
			continue
		}
		if unix.Kill(p.pid, 0) == nil {
			out = append(out, p)
		}
	}
	return out, nil
}

func membersLine(ps []info) string {
	var b strings.Builder
	b.WriteString("members")
	for _, p := range ps {
		fmt.Fprintf(&b, " %d:%d", p.pid, p.start)
	}
	return b.String()
}

func exitCode(cmd *exec.Cmd, err error) (int, error) {
	if err == nil {
		return 0, nil
	}
	if _, ok := errors.AsType[*exec.ExitError](err); !ok {
		return 1, fmt.Errorf("sandbox-init: wait for %s: %w", cmd.Path, err)
	}
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal()), nil
	}
	return cmd.ProcessState.ExitCode(), nil
}
