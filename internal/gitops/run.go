package gitops

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/changes"
)

const (
	defaultTimeout  = time.Minute
	transferTimeout = 30 * time.Minute
	maxStderr       = 300
)

type Opts struct {
	// Lock serializes writes to one repository with the copies made in it
	Lock    func(repo string) (unlock func())
	Timeout time.Duration
}

type Git struct {
	lock    func(repo string) func()
	timeout time.Duration
	budget  int64
}

func New(o Opts) *Git {
	g := &Git{lock: o.Lock, timeout: o.Timeout, budget: maxSetBytes}
	if g.lock == nil {
		g.lock = func(string) func() { return func() {} }
	}
	if g.timeout <= 0 {
		g.timeout = defaultTimeout
	}
	return g
}

// the host narrows its own PATH to folders no agent can write, so a lookup here never finds an agent's program
func Program(name string) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("find %s: %w", name, err)
	}
	return path, nil
}

type exitError struct {
	cmd    string
	code   int
	err    error
	stderr string
}

func (e *exitError) Error() string {
	return fmt.Sprintf("git %s: %v: %s", e.cmd, e.err, e.stderr)
}

func (e *exitError) Unwrap() error { return e.err }

func exitCode(err error) int {
	var e *exitError
	if errors.As(err, &e) {
		return e.code
	}
	return -1
}

type call struct {
	stdin   []byte
	env     []string
	raw     bool
	timeout time.Duration
}

func (g *Git) run(ctx context.Context, repo string, args ...string) (string, error) {
	return g.exec(ctx, repo, call{}, args...)
}

func (g *Git) exec(ctx context.Context, repo string, c call, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(c.timeout, g.timeout))
	defer cancel()

	git, err := Program("git")
	if err != nil {
		return "", err
	}

	global := changes.Forced(os.DevNull)
	if len(args) > 0 && !slices.Contains([]string{"push", "fetch", "ls-remote", "lfs"}, args[0]) {
		global = append(global, changes.ExplicitBare()...)
	}
	if repo != "" {
		global = append(global, "-C", repo)
	}
	cmd := exec.CommandContext(ctx, git, slices.Concat(global, args)...)
	if repo == "" {
		// a repository the process happens to run in must not lend its config
		cmd.Dir = os.TempDir()
	}
	cmd.Env = append(changes.Environ(), c.env...)
	cmd.WaitDelay = time.Second
	if c.stdin != nil {
		cmd.Stdin = bytes.NewReader(c.stdin)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if r := []rune(msg); len(r) > maxStderr {
			msg = string(r[:maxStderr])
		}
		code := -1
		if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
			code = exit.ExitCode()
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return stdout.String(), &exitError{cmd: args[0], code: code, err: err, stderr: msg}
	}
	if c.raw {
		return stdout.String(), nil
	}
	return strings.TrimSpace(stdout.String()), nil
}
