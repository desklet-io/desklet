package folders

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/changes"
)

const (
	detectTimeout = 15 * time.Second
	gitTimeout    = 5 * time.Minute
)

type Git struct {
	Git         bool
	CanWorktree bool
}

func Detect(ctx context.Context, path string) (Git, error) {
	ctx, cancel := context.WithTimeout(ctx, detectTimeout)
	defer cancel()

	out, err := git(ctx, path, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-dir", "--git-common-dir")
	if err != nil {
		if ctx.Err() != nil {
			return Git{}, fmt.Errorf("detect git: %w", ctx.Err())
		}
		return Git{}, nil
	}

	lines := strings.Split(out, "\n")
	if len(lines) != 3 {
		return Git{}, fmt.Errorf("detect git: unexpected rev-parse output %q", out)
	}

	top, gitDir, commonDir := ResolveLoose(lines[0]), ResolveLoose(lines[1]), ResolveLoose(lines[2])
	if !samePath(top, ResolveLoose(path)) || !samePath(gitDir, commonDir) {
		return Git{Git: true}, nil
	}

	if _, err := git(ctx, path, "rev-parse", "--verify", "-q", "HEAD^{commit}"); err != nil {
		if ctx.Err() != nil {
			return Git{}, fmt.Errorf("detect git: %w", ctx.Err())
		}
		return Git{Git: true}, nil
	}
	return Git{Git: true, CanWorktree: true}, nil
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	return runGit(ctx, []string{"-C", dir}, args)
}

func runGit(ctx context.Context, global, args []string) (string, error) {
	return runGitEnv(ctx, nil, global, args)
}

func runGitEnv(ctx context.Context, env, global, args []string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "git", slices.Concat(changes.Forced(os.DevNull), changes.ExplicitBare(), global, args)...)
	cmd.Env = append(changes.Environ(), env...)
	// a child git leaves behind can hold the output pipes open past the kill
	cmd.WaitDelay = time.Second

	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

func pathKey(p string) string {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

func samePath(a, b string) bool {
	return pathKey(a) == pathKey(b)
}
