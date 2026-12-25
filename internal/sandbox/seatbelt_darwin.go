package sandbox

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

const sandboxExec = "/usr/bin/sandbox-exec"

func Wrap(cmd *exec.Cmd, p Policy) error {
	if cmd.Err != nil {
		return fmt.Errorf("wrap %s: %w", cmd.Path, cmd.Err)
	}

	if p.Control && p.Exe == "" {
		return fmt.Errorf("wrap %s: the supervisor needs the desklet program", cmd.Path)
	}

	profile, params := SeatbeltProfile(p)
	args := make([]string, 0, 9+2*len(params)+len(cmd.Args))
	args = append(args, sandboxExec, "-p", profile)
	for _, param := range params {
		args = append(args, "-D", param)
	}
	args = append(args, "--")
	if p.Control {
		args = append(args, p.Exe, "host", "sandbox-init", "--control", "--")
	}
	args = append(args, cmd.Path)
	if len(cmd.Args) > 1 {
		args = append(args, cmd.Args[1:]...)
	}

	cmd.Path, cmd.Args = sandboxExec, args
	return nil
}

func Available(ctx context.Context) error {
	if _, err := os.Stat(sandboxExec); err != nil {
		return fmt.Errorf("sandbox-exec is missing: %w", err)
	}

	out, err := exec.CommandContext(ctx, sandboxExec, "-p", "(version 1)(allow default)", "--", "/usr/bin/true").CombinedOutput()
	if err != nil {
		return fmt.Errorf("sandbox-exec does not run: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
