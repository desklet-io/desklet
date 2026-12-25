//go:build linux || darwin

package proc

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type Process struct {
	cmd     *exec.Cmd
	rec     Record
	wrapper bool
	lead    *leader
	frozen  []info
	list    func() ([]info, error)
}

type info struct {
	pid     int
	ppid    int
	pgid    int
	start   uint64
	zombie  bool
	stopped bool
}

const (
	pollEvery    = 20 * time.Millisecond
	minProcSpare = 256
	runNice      = 5
)

func hide(*exec.Cmd) {}

// a run's processes inherit both, so a forking or busy agent leaves the person room and a responsive computer
func LimitRun() {
	capProcesses()
	// nice is per thread on Linux, so the whole group is lowered, not only the calling thread
	_ = unix.Setpriority(unix.PRIO_PGRP, 0, runNice)
}

func capProcesses() {
	var lim unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NPROC, &lim); err != nil {
		return
	}
	limit, ok := processCap(processSlots(lim.Max))
	if !ok {
		return
	}
	_ = unix.Setrlimit(unix.RLIMIT_NPROC, &unix.Rlimit{Cur: min(lim.Cur, limit), Max: min(lim.Max, limit)})
}

func processCap(slots uint64) (uint64, bool) {
	spare := max(slots/4, minProcSpare)
	if slots <= 2*spare {
		return 0, false
	}
	return slots - spare, true
}

func Start(cmd *exec.Cmd) (*Process, error) {
	return StartWith(cmd, StartOpts{})
}

func StartWith(cmd *exec.Cmd, o StartOpts) (*Process, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	if o.Session {
		cmd.SysProcAttr.Setsid = true
	} else {
		cmd.SysProcAttr.Setpgid = true
	}
	setDeathSignal(cmd.SysProcAttr)

	var host []*os.File
	if o.Leader && runtime.GOOS == "darwin" {
		files, err := leaderPipes(cmd)
		if err != nil {
			return nil, err
		}
		host = files
	}
	closeHost := func() {
		for _, f := range host {
			_ = f.Close()
		}
	}

	err := cmd.Start()
	if host != nil {
		for _, f := range cmd.ExtraFiles {
			_ = f.Close()
		}
	}
	if err != nil {
		closeHost()
		return nil, fmt.Errorf("start %s: %w", cmd.Path, err)
	}

	pid := cmd.Process.Pid
	self, err := lookup(pid)
	if err != nil {
		closeHost()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("read the identity of %d: %w", pid, err)
	}

	p := &Process{cmd: cmd, rec: Record{PID: pid, PGID: pid, Start: self.start, Boot: BootID()}, wrapper: o.Wrapper,
		list: procs}
	if host != nil {
		p.lead = newLeader(host[0], host[1])
	}
	return p, nil
}

// the supervisor reads its commands on fd 3 and answers on fd 4
func leaderPipes(cmd *exec.Cmd) ([]*os.File, error) {
	if len(cmd.ExtraFiles) > 0 {
		return nil, errors.New("start the supervisor: the command already passes extra files")
	}

	cmdR, cmdW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("make the supervisor's control pipe: %w", err)
	}
	replyR, replyW, err := os.Pipe()
	if err != nil {
		_, _ = cmdR.Close(), cmdW.Close()
		return nil, fmt.Errorf("make the supervisor's reply pipe: %w", err)
	}

	cmd.ExtraFiles = []*os.File{cmdR, replyW}
	return []*os.File{cmdW, replyR}, nil
}

func (p *Process) Contained() bool {
	return p.lead == nil || !p.lead.broken.Load()
}

func (p *Process) uncontained(op string, err error) error {
	if p.lead != nil {
		p.lead.broken.Store(true)
	}
	if err == nil {
		return fmt.Errorf("%s process %d: %w", op, p.rec.PID, ErrUncontained)
	}
	return fmt.Errorf("%s process %d: %w: %w", op, p.rec.PID, ErrUncontained, err)
}

func (p *Process) Stop(grace time.Duration) error {
	if p.lead == nil {
		return p.stopTree(grace)
	}

	// a failed listing still lets the supervisor stop the run, and the stop is then reported as uncontained
	targets, lerr := collect(p.rec, p.list)

	_, err := p.lead.request("term", "ok")
	lerr = errors.Join(lerr, ignoreDone(err))
	// the supervisor kills the whole run on a signal, which would cut the grace period short
	send(without(targets, p.rec.PID), unix.SIGTERM)
	p.lead.wait(grace)

	if _, err := p.lead.request("kill", "left"); err != nil {
		lerr = errors.Join(lerr, ignoreDone(err))
	}

	p.lead.wait(time.Second)
	_ = p.lead.control.Close()

	terr := p.stopTree(0)
	if lerr != nil || !p.Contained() {
		return p.uncontained("stop", errors.Join(lerr, terr))
	}
	return terr
}

func (p *Process) stopTree(grace time.Duration) error {
	targets, err := collect(p.rec, p.list)
	if err != nil {
		return p.uncontained("stop", err)
	}

	term := targets
	if p.wrapper {
		term = without(targets, p.rec.PID)
	}
	send(term, unix.SIGTERM)
	left := waitGone(targets, grace)
	if len(left) == 0 {
		return nil
	}

	more, err := collect(p.rec, p.list)
	left = merge(left, more)
	if err != nil {
		send(left, unix.SIGKILL)
		return p.uncontained("stop", err)
	}
	send(left, unix.SIGKILL)

	if rest := waitGone(left, time.Second); len(rest) > 0 {
		return fmt.Errorf("stop process %d: %d processes still running", p.rec.PID, len(rest))
	}
	return nil
}

// the members let Thaw and Reap reach a stopped process that has left the tree and the group
func (p *Process) Freeze() ([]Member, error) {
	if p.lead == nil {
		err := p.freezeTree()
		return p.members(), err
	}

	all, err := p.lead.freeze()
	err = ignoreDone(err)
	p.frozen = all
	if err == nil && p.Contained() {
		return p.members(), nil
	}
	_ = p.freezeTree()
	return p.members(), p.uncontained("freeze", err)
}

// a second pass stops the processes forked while the first one ran
func (p *Process) freezeTree() error {
	for range 2 {
		targets, err := collect(p.rec, p.list)
		if err != nil {
			return p.uncontained("freeze", err)
		}
		send(targets, unix.SIGSTOP)
		p.frozen = merge(p.frozen, targets)
	}

	deadline := time.Now().Add(time.Second)
	for slices.ContainsFunc(p.frozen, unstopped) {
		if !time.Now().Before(deadline) {
			return fmt.Errorf("freeze process %d: a process did not stop", p.rec.PID)
		}
		time.Sleep(pollEvery)
	}

	targets, err := collect(p.rec, p.list)
	if err != nil {
		return p.uncontained("freeze", err)
	}
	if slices.ContainsFunc(targets, unstopped) {
		p.frozen = merge(p.frozen, targets)
		return fmt.Errorf("freeze process %d: a process is still running", p.rec.PID)
	}
	return nil
}

func (p *Process) members() []Member {
	out := make([]Member, 0, len(p.frozen))
	for _, f := range p.frozen {
		out = append(out, Member{PID: f.pid, Start: f.start})
	}
	return out
}

func unstopped(p info) bool {
	now, err := lookup(p.pid)
	return err == nil && !now.zombie && !now.stopped && now.start == p.start
}

func (p *Process) Thaw() error {
	var lerr error
	if p.lead != nil {
		_, err := p.lead.request("cont", "ok")
		lerr = ignoreDone(err)
	}

	targets, err := collect(p.rec, p.list)
	send(merge(targets, p.frozen), unix.SIGCONT)
	p.frozen = nil

	if err != nil || lerr != nil {
		return p.uncontained("thaw", errors.Join(lerr, err))
	}
	return nil
}

func SameBoot(boot string) bool {
	return boot != "" && boot == BootID()
}

func Reap(rec Record) (int, error) {
	// after a restart of the computer the pids and groups of a record belong to unrelated processes
	if !SameBoot(rec.Boot) {
		return 0, nil
	}

	// a frozen process that left the tree and the group is reached only through the members saved at the freeze
	targets, err := collect(rec, procs)
	targets = merge(targets, slices.DeleteFunc(frozenInfos(rec.Frozen), func(p info) bool { return !alive(p) }))
	if err != nil {
		send(targets, unix.SIGKILL)
		return 0, err
	}

	send(targets, unix.SIGKILL)
	if rest := waitGone(targets, time.Second); len(rest) > 0 {
		return len(targets) - len(rest), fmt.Errorf("reap process %d: %d processes still running", rec.PID, len(rest))
	}
	return len(targets), nil
}

func Identity(pid int) (uint64, error) {
	p, err := lookup(pid)
	if err != nil {
		return 0, err
	}
	if p.zombie {
		return 0, errGone
	}
	return p.start, nil
}

// a live process at the leader's pid with another start time means the pid, and so the group, was reused
func collect(rec Record, list func() ([]info, error)) ([]info, error) {
	table, err := list()
	if err != nil {
		return nil, fmt.Errorf("list processes: %w", err)
	}

	byPID := make(map[int]info, len(table))
	children := make(map[int][]info)
	for _, p := range table {
		byPID[p.pid] = p
		children[p.ppid] = append(children[p.ppid], p)
	}

	leader, ok := byPID[rec.PID]
	leaderLive := ok && !leader.zombie
	if leaderLive && leader.start != rec.Start {
		return nil, nil
	}

	seen := map[int]bool{}
	var out []info
	add := func(p info) {
		if !seen[p.pid] && !p.zombie && p.pid != unix.Getpid() {
			seen[p.pid] = true
			out = append(out, p)
		}
	}

	if leaderLive {
		queue := []info{leader}
		for len(queue) > 0 {
			p := queue[0]
			queue = queue[1:]
			add(p)
			for _, c := range children[p.pid] {
				if c.start >= rec.Start && !seen[c.pid] {
					queue = append(queue, c)
				}
			}
		}
	}

	if rec.PGID > 0 {
		for _, p := range table {
			if p.pgid == rec.PGID && p.start >= rec.Start {
				add(p)
			}
		}
	}
	return out, nil
}

func without(targets []info, pid int) []info {
	return slices.DeleteFunc(slices.Clone(targets), func(t info) bool { return t.pid == pid })
}

func merge(a, b []info) []info {
	out := slices.Clone(a)
	for _, p := range b {
		if !slices.ContainsFunc(out, func(o info) bool { return o.pid == p.pid && o.start == p.start }) {
			out = append(out, p)
		}
	}
	return out
}

func frozenInfos(ms []Member) []info {
	out := make([]info, 0, len(ms))
	for _, m := range ms {
		out = append(out, info{pid: m.PID, start: m.Start})
	}
	return out
}

func send(targets []info, sig unix.Signal) {
	for _, p := range targets {
		if alive(p) {
			_ = unix.Kill(p.pid, sig)
		}
	}
}

func waitGone(targets []info, limit time.Duration) []info {
	deadline := time.Now().Add(limit)
	for {
		var left []info
		for _, p := range targets {
			if alive(p) {
				left = append(left, p)
			}
		}
		if len(left) == 0 || !time.Now().Before(deadline) {
			return left
		}
		time.Sleep(pollEvery)
	}
}

func alive(p info) bool {
	now, err := lookup(p.pid)
	if err != nil {
		return !errors.Is(err, errGone)
	}
	return !now.zombie && now.start == p.start
}
