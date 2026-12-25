package changes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"
)

func CopySource(cp string) (string, bool) {
	copies := filepath.Dir(filepath.Clean(cp))
	if filepath.Base(copies) != "worktrees" || filepath.Base(filepath.Dir(copies)) != ".desklet" {
		return "", false
	}
	return filepath.Dir(filepath.Dir(copies)), true
}

func DependencyTarget(cp, rel string) (string, bool) {
	source, ok := CopySource(cp)
	if !ok {
		return "", false
	}
	return filepath.Join(source, filepath.FromSlash(rel)), true
}

// a link the host made from .desklet/copy.toml is the folder's own ignored path, so no snapshot of the copy holds it
func IsDependencyLink(cp, rel string) bool {
	want, ok := DependencyTarget(cp, rel)
	if !ok {
		return false
	}
	got, err := os.Readlink(filepath.Join(cp, filepath.FromSlash(rel)))
	return err == nil && got == want
}

func ReadTree(ctx context.Context, dir, store, tree, path string) ([]byte, error) {
	o, err := openStored(ctx, dir, store)
	if err != nil {
		return nil, err
	}
	defer o.close()

	return o.readBlob(tree, path)
}

func ReadCommit(ctx context.Context, dir, store, commit, path string) ([]byte, error) {
	o, err := openStored(ctx, dir, store)
	if err != nil {
		return nil, err
	}
	defer o.close()

	tree, err := o.commitTree(commit)
	if err != nil {
		return nil, err
	}
	if o.bad[commit] {
		return nil, fmt.Errorf("%w: %s", ErrTampered, commit)
	}
	return o.readBlob(tree, path)
}

func openStored(ctx context.Context, dir, store string) (*objects, error) {
	b := &Base{Dir: dir}
	common, err := b.discover(ctx)
	if err != nil {
		return nil, err
	}

	g := &gitCmd{dir: dir, gitDir: b.GitDir, hooks: os.DevNull, objects: filepath.Join(common, "objects"),
		alts: storeObjects(store), index: filepath.Join(common, "desklet-no-index")}
	return g.openObjects(ctx)
}

func Ignored(ctx context.Context, folder string, paths []string) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()

	var in bytes.Buffer
	for _, p := range paths {
		in.WriteString(p + "\x00")
	}
	args := slices.Concat(Forced(os.DevNull), ExplicitBare(), []string{"-C", folder, "check-ignore", "--stdin", "-z"})
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = Environ()
	cmd.WaitDelay = time.Second
	cmd.Stdin = &in
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	// check-ignore exits 1 when no path is ignored
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		err = nil
	}
	if err != nil {
		return nil, gitError("check-ignore", err, stderr.String())
	}

	ignored := map[string]bool{}
	for _, p := range splitZ(out) {
		ignored[p] = true
	}
	return ignored, nil
}
