package gitops

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/changes"
)

const (
	MinMajor = 2
	MinMinor = 43

	sshAddTimeout = 15 * time.Second
)

type AgentState string

const (
	AgentMissing     AgentState = "missing"
	AgentUnreachable AgentState = "unreachable"
	AgentNoKeys      AgentState = "no_keys"
	AgentReady       AgentState = "ready"
)

type SignIn struct {
	Agent  AgentState `json:"sshAgent"`
	Helper bool       `json:"credentialHelper"`
}

func Supported(version string) bool {
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return false
	}

	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return false
	}
	return major > MinMajor || major == MinMajor && minor >= MinMinor
}

// the service gets the service manager's socket, which may differ from the terminal's
func ServiceSSHAuthSock(ctx context.Context) string {
	if sock, ok := serviceSSHAuthSock(ctx); ok {
		return sock
	}
	return os.Getenv("SSH_AUTH_SOCK")
}

func (g *Git) SignIn(ctx context.Context, sock string) SignIn {
	s := SignIn{Agent: agentState(ctx, sock)}
	_, err := g.run(ctx, "", "config", "--get-regexp", `^credential\..*helper$`)
	s.Helper = err == nil
	return s
}

func agentState(ctx context.Context, sock string) AgentState {
	if sock == "" {
		return AgentMissing
	}
	sshAdd, err := Program("ssh-add")
	if err != nil {
		return AgentUnreachable
	}

	ctx, cancel := context.WithTimeout(ctx, sshAddTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, sshAdd, "-l")
	cmd.Env = append(changes.Environ(), "SSH_AUTH_SOCK="+sock)
	cmd.WaitDelay = time.Second

	err = cmd.Run()
	if err == nil {
		return AgentReady
	}
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && exit.ExitCode() == 1 {
		return AgentNoKeys
	}
	return AgentUnreachable
}

func (g *Git) UsesLFS(ctx context.Context, repo string) bool {
	uses, err := g.usesLFS(ctx, repo, "HEAD")
	return err == nil && uses
}
