package hoststate

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/changes"
)

type Base struct {
	Unavailable string              `json:"unavailable,omitempty"`
	Git         *changes.Base       `json:"git,omitempty"`
	Folder      *changes.FolderBase `json:"folder,omitempty"`
}

type Worktree struct {
	Folder string         `json:"folder"`
	Path   string         `json:"path"`
	Branch string         `json:"branch"`
	Base   changes.Commit `json:"base"`
	// the commit the task branch starts at; empty in an older host's record, whose snapshot commit is in the repository
	Start string `json:"start,omitempty"`
	// the task branch's tip as Desklet last set it; empty in an older host's record
	Tip        string `json:"tip,omitempty"`
	Reviewed   string `json:"reviewed,omitempty"`
	Tampered   bool   `json:"tampered,omitempty"`
	Snapshot   bool   `json:"snapshot,omitempty"`
	BaseBranch string `json:"baseBranch,omitempty"`
	// the pull request head the copy started from, fetched from the remote
	PRHead string     `json:"prHead,omitempty"`
	Merge  *CopyMerge `json:"merge,omitempty"`
	// the commit the host made from the reviewed tree and the delivery it made it for; a new review drops them
	Committed    string `json:"committed,omitempty"`
	CommittedFor string `json:"committedFor,omitempty"`
	// the boot of the computer a run of this copy ended in with processes it could not stop
	LeftoverBoot string    `json:"leftoverBoot,omitempty"`
	CreatedAt    time.Time `json:"createdAt"`
}

// CopyMerge is the merge a resolution attempt was prepared from; Base is that run's change base, not the task's
type CopyMerge struct {
	Run    string         `json:"run"`
	Target string         `json:"target"`
	Source string         `json:"source"`
	Base   changes.Commit `json:"base"`
	Files  []string       `json:"files,omitempty"`
	Named  string         `json:"named,omitempty"`
	// the copy's branch tip and review before the preparation, put back when the attempt is not used
	Tip      string         `json:"tip,omitempty"`
	Back     changes.Commit `json:"back,omitzero"`
	Reviewed string         `json:"reviewed,omitempty"`
	Tampered bool           `json:"tampered,omitempty"`
	// the copy holds the merge result, so a resumed run keeps the agent's work over it
	Ready bool `json:"ready,omitempty"`
}

type CopyAction struct {
	Run       string    `json:"run"`
	Task      string    `json:"task"`
	Kind      string    `json:"kind"`
	Folder    string    `json:"folder"`
	State     string    `json:"state,omitempty"`
	Files     []string  `json:"files,omitempty"`
	Error     string    `json:"error,omitempty"`
	Staged    bool      `json:"staged,omitempty"`
	Unstaged  []string  `json:"unstaged,omitempty"`
	StartedAt time.Time `json:"startedAt"`
}

func (d *Dir) SaveWorktree(task string, w Worktree) error {
	path, err := d.idPath(task, "worktrees", task+".json")
	if err != nil {
		return err
	}
	return writeJSON(path, w)
}

func (d *Dir) LoadWorktree(task string) (Worktree, bool, error) {
	path, err := d.idPath(task, "worktrees", task+".json")
	if err != nil {
		return Worktree{}, false, err
	}

	var w Worktree
	if err := readJSON(path, &w); err != nil {
		return Worktree{}, false, err
	}
	return w, w.Base.Commit != "", nil
}

func (d *Dir) DeleteWorktree(task string) error {
	path, err := d.idPath(task, "worktrees", task+".json")
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete worktree record %s: %w", task, err)
	}
	if err := os.RemoveAll(filepath.Join(d.root, "bases", task)); err != nil {
		return fmt.Errorf("delete the base store %s: %w", task, err)
	}
	return nil
}

func (d *Dir) BaseStore(task string) (string, error) {
	path, err := d.idPath(task, "bases", task)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return "", fmt.Errorf("make the base store %s: %w", task, err)
	}
	return path, nil
}

func (d *Dir) PruneBases(keep func(task string) bool) error {
	dir := filepath.Join(d.root, "bases")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list base stores: %w", err)
	}

	for _, e := range entries {
		if _, recorded, err := d.LoadWorktree(e.Name()); err != nil || recorded || keep(e.Name()) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return fmt.Errorf("remove base store %s: %w", e.Name(), err)
		}
	}
	return nil
}

func (d *Dir) SaveCopyAction(a CopyAction) error {
	path, err := d.idPath(a.Run, "copies", a.Run+".json")
	if err != nil {
		return err
	}
	return writeJSON(path, a)
}

func (d *Dir) LoadCopyAction(run string) (CopyAction, bool, error) {
	path, err := d.idPath(run, "copies", run+".json")
	if err != nil {
		return CopyAction{}, false, err
	}

	var a CopyAction
	if err := readJSON(path, &a); err != nil {
		return CopyAction{}, false, err
	}
	return a, a.Run != "", nil
}

func (d *Dir) CopyActions() ([]CopyAction, error) {
	entries, err := os.ReadDir(filepath.Join(d.root, "copies"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list copy actions: %w", err)
	}

	var list []CopyAction
	for _, e := range entries {
		run, ok := strings.CutSuffix(e.Name(), ".json")
		if e.IsDir() || !ok {
			continue
		}
		a, found, err := d.LoadCopyAction(run)
		if err != nil {
			return nil, err
		}
		if found {
			list = append(list, a)
		}
	}
	return list, nil
}

func (d *Dir) DeleteCopyAction(run string) error {
	path, err := d.idPath(run, "copies", run+".json")
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete copy action %s: %w", run, err)
	}
	return nil
}

func (d *Dir) IndexPath(workingCopy string) string {
	sum := sha256.Sum256([]byte(workingCopy))
	return filepath.Join(d.root, "indexes", hex.EncodeToString(sum[:])[:12])
}

func (d *Dir) SnapshotDir(run string) (string, error) {
	return d.idPath(run, "snapshots", run)
}

func (d *Dir) PruneSnapshots(keep func(run string) bool) error {
	dir := filepath.Join(d.root, "snapshots")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list snapshots: %w", err)
	}

	for _, e := range entries {
		if keep(e.Name()) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return fmt.Errorf("remove snapshot %s: %w", e.Name(), err)
		}
	}
	return nil
}

func (d *Dir) removeSnapshot(run string) error {
	path, err := d.SnapshotDir(run)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove snapshot %s: %w", run, err)
	}
	return nil
}
