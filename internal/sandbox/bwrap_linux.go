package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func Wrap(cmd *exec.Cmd, p Policy) error {
	if cmd.Err != nil {
		return fmt.Errorf("wrap %s: %w", cmd.Path, cmd.Err)
	}

	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		return fmt.Errorf("wrap %s: %w", cmd.Path, err)
	}
	if err := makeMountPoints(p); err != nil {
		return err
	}

	argv := append([]string{cmd.Path}, cmd.Args[1:]...)
	args, err := BwrapArgs(p, argv)
	if err != nil {
		return fmt.Errorf("wrap %s: %w", cmd.Path, err)
	}

	cmd.Path, cmd.Args = bwrap, append([]string{bwrap}, args...)
	return nil
}

func makeMountPoints(p Policy) error {
	dirs := []string{filepath.Join(p.Folder, ".desklet")}
	if info, err := os.Stat(p.GitDir); err == nil && info.IsDir() {
		dirs = append(dirs, filepath.Join(p.GitDir, "hooks"))
	}

	// bwrap denies only paths that exist, and a plain run can write every other git folder
	if p.Worktree == "" {
		worktrees := filepath.Join(p.GitDir, "worktrees")
		for _, d := range p.GitMetaDirs {
			if _, err := os.Lstat(filepath.Join(d, "config")); err == nil && !samePath(filepath.Dir(d), worktrees) {
				dirs = append(dirs, filepath.Join(d, "hooks"))
			}
		}
	}

	for _, d := range dirs {
		err := os.Mkdir(d, 0o755) //nolint:gosec // a folder inside the person's own folder
		if err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("bwrap: create the mount point %s: %w", d, err)
		}
	}
	return makePlaceholders(placeholderPaths(p))
}

func tmpfsSize() uint64 {
	var info unix.Sysinfo_t
	if err := unix.Sysinfo(&info); err != nil {
		return 0
	}
	return uint64(info.Totalram) * uint64(info.Unit) / 4 //nolint:unconvert // Totalram is uint32 on 32-bit Linux
}
