package host

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/hoststate"
)

const (
	deskFolderLabel  = "Only your desks"
	textBadTask      = "Desklet sent a task id this computer cannot use."
	textNoDeskFolder = "Could not make an empty folder for this task: %s. Pick a folder for this agent in Desklet."
)

func (s *Supervisor) deskFolder(task string) (f hoststate.Folder, refusal string) {
	if !hoststate.ValidID(task) {
		return hoststate.Folder{}, textBadTask
	}
	if !filepath.IsAbs(s.opts.Home) {
		return hoststate.Folder{}, fmt.Sprintf(textNoDeskFolder, "the home folder is unknown")
	}

	path := filepath.Join(folders.OwnFolder(folders.ResolveLoose(s.opts.Home)), task)
	return hoststate.Folder{Path: path, Label: deskFolderLabel, InPlace: true, Own: true}, ""
}

func (r *runner) prepareDeskFolder(ctx context.Context) error {
	if !r.start.Agent.DeskOnly {
		return nil
	}
	if err := makeDeskFolder(ctx, r.folder.Path); err != nil {
		return failf(textNoDeskFolder, clip(err.Error(), maxWorktreeText))
	}
	return nil
}

func makeDeskFolder(ctx context.Context, path string) error {
	for _, p := range []string{filepath.Dir(path), path} {
		if err := os.Mkdir(p, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}

		info, err := os.Lstat(p)
		switch {
		case err != nil:
			return err
		case info.Mode()&fs.ModeSymlink != 0:
			return fmt.Errorf("%s is a link", p)
		case !info.IsDir():
			return fmt.Errorf("%s is not a folder", p)
		}
	}

	git, err := folders.Detect(ctx, path)
	if err != nil {
		return err
	}
	if git.Git {
		return fmt.Errorf("%s is inside a git repository", path)
	}
	return nil
}

// the caller holds s.mu, so a run that is about to use the folder is already active
func (s *Supervisor) removeDeskFolder(rec hoststate.Run) {
	if !rec.DeskOnly {
		return
	}
	for _, other := range s.active {
		if other.folder.Path == rec.Cwd {
			return
		}
	}

	// os.Remove would also delete a file or a link of the person that made the run fail
	if info, err := os.Lstat(rec.Cwd); err != nil || !info.IsDir() {
		return
	}
	if err := os.Remove(rec.Cwd); err != nil {
		s.log.Debug("kept the task's folder", "run", rec.Run, "err", err)
	}
}
