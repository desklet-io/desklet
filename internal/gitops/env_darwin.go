package gitops

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

// a launchd service starts without the login session's ssh agent socket
func serviceSSHAuthSock(ctx context.Context) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	out, err := exec.CommandContext(ctx, "/bin/launchctl", "getenv", "SSH_AUTH_SOCK").Output()
	if err != nil {
		return "", false
	}
	sock := strings.TrimSpace(string(out))
	return sock, sock != ""
}
