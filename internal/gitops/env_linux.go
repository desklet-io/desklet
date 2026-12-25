package gitops

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

// the systemd user manager's environment is the service's, whatever the terminal holds
func serviceSSHAuthSock(ctx context.Context) (string, bool) {
	systemctl, err := Program("systemctl")
	if err != nil {
		return "", false
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, systemctl, "--user", "show-environment").Output()
	if err != nil {
		return "", false
	}
	return managerSSHAuthSock(string(out)), true
}

func managerSSHAuthSock(env string) string {
	for line := range strings.SplitSeq(env, "\n") {
		if sock, ok := strings.CutPrefix(line, "SSH_AUTH_SOCK="); ok {
			return sock
		}
	}
	return ""
}
