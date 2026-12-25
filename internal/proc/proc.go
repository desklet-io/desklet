package proc

import (
	"context"
	"errors"
	"os/exec"
)

var errGone = errors.New("no such process")

var ErrUncontained = errors.New("the run's processes could not all be stopped")

type StartOpts struct {
	Session bool
	// the leader only wraps the agent and dies at once on SIGTERM (bwrap), so Stop asks the processes below it first
	Wrapper bool
	Leader  bool
}

type Record struct {
	PID    int
	PGID   int
	Start  uint64
	Boot   string
	Frozen []Member
}

type Member struct {
	PID   int    `json:"pid"`
	Start uint64 `json:"start"`
}

func (p *Process) Record() Record {
	return p.rec
}

func (p *Process) Wait() error {
	return p.cmd.Wait()
}

func Command(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	hide(cmd)
	return cmd
}
