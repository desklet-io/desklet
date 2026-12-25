package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/desklet-io/desklet/internal/changes"
)

const HeadRef = "HEAD"

type Refs map[string]string

func SnapshotRefs(ctx context.Context, gitDir string) (Refs, error) {
	out, err := git(ctx, gitDir, "for-each-ref", "--format=%(objectname) %(refname)")
	if err != nil {
		return nil, err
	}

	refs := Refs{}
	for line := range strings.Lines(out) {
		if id, name, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
			refs[name] = id
		}
	}

	head, err := snapshotHead(ctx, gitDir)
	if err != nil {
		return nil, err
	}
	refs[HeadRef] = head
	return refs, nil
}

func snapshotHead(ctx context.Context, gitDir string) (string, error) {
	target, err := git(ctx, gitDir, "symbolic-ref", "-q", HeadRef)
	if err == nil {
		return "-> " + strings.TrimSpace(target), nil
	}
	if exit := (*exec.ExitError)(nil); !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return "", err
	}

	id, err := git(ctx, gitDir, "rev-parse", "-q", "--verify", HeadRef)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(id), nil
}

func HeadBranch(refs Refs) string {
	branch, ok := strings.CutPrefix(refs[HeadRef], "-> ")
	if !ok {
		return ""
	}
	return branch
}

func CheckedOut(ctx context.Context, gitDir string) (map[string]bool, error) {
	out, err := git(ctx, gitDir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}

	branches := map[string]bool{}
	for line := range strings.Lines(out) {
		if ref, ok := strings.CutPrefix(strings.TrimSpace(line), "branch "); ok {
			branches[ref] = true
		}
	}
	return branches, nil
}

func ChangedRefs(before, after Refs, skip map[string]bool) []string {
	var changed []string
	for name, id := range before {
		if !skip[name] && after[name] != id {
			changed = append(changed, name)
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok && !skip[name] {
			changed = append(changed, name)
		}
	}

	slices.Sort(changed)
	return changed
}

func git(ctx context.Context, gitDir string, args ...string) (string, error) {
	cmd := GitCommand(ctx, append([]string{"--git-dir", gitDir}, args...)...)

	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func GitCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", slices.Concat(changes.Forced(os.DevNull), changes.ExplicitBare(), args)...)
	cmd.Env = changes.Environ()
	return cmd
}
