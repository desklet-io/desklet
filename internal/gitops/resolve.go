package gitops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/desklet-io/desklet/internal/changes"
)

const markerMessage = "Desklet: the merge to resolve\n"

var (
	ErrBadCommit     = errors.New("not a commit id")
	ErrCopyUnchanged = errors.New("the copy is unchanged")
)

var markerIdentity = []string{"GIT_AUTHOR_NAME=Desklet", "GIT_AUTHOR_EMAIL=desklet@localhost",
	"GIT_COMMITTER_NAME=Desklet", "GIT_COMMITTER_EMAIL=desklet@localhost"}

type NotTextError struct{ Paths []string }

func (e *NotTextError) Error() string {
	return "conflicts that need a side picked: " + strings.Join(e.Paths, ", ")
}

type ResolveCopy struct {
	Repo   string
	Copy   string
	Branch string
	Target string
	Source string
	Store  string
	// the task's base store, the only place the marker and the merge's objects are written to
	Bases string
	// called before the copy changes, so a crash mid-way leaves a record to resume or restore from
	Planned func(p PreparedCopy) error
}

type PreparedCopy struct {
	Base     changes.Commit
	Tip      string
	Files    []string
	OnSource bool
	Back     changes.Commit
}

// the copy holds the merge result as files over its unmoved branch, so the agent's change set holds only its resolution
func (g *Git) PrepareResolution(ctx context.Context, c ResolveCopy) (PreparedCopy, error) {
	if !strings.HasPrefix(c.Branch, DeskletPrefix) {
		return PreparedCopy{}, fmt.Errorf("%w: %q", ErrBadBranch, c.Branch)
	}
	if !CommitID(c.Target) || !CommitID(c.Source) {
		return PreparedCopy{}, ErrBadCommit
	}

	unlock := g.lock(c.Repo)
	defer unlock()

	env, err := g.storeEnv(ctx, c.Repo, c.Bases)
	if err != nil {
		return PreparedCopy{}, err
	}
	tree, stages, err := g.mergeTree(ctx, c.Repo, env, c.Target, c.Source)
	if err != nil {
		return PreparedCopy{}, err
	}

	var files []string
	if len(stages) > 0 {
		set, err := g.conflictSet(ctx, c.Repo, env, stages)
		if err != nil {
			return PreparedCopy{}, err
		}
		var picks []string
		for _, f := range set.Files {
			files = append(files, f.Path)
			if f.Kind != KindText {
				picks = append(picks, f.Path)
			}
		}
		if len(picks) > 0 {
			return PreparedCopy{}, &NotTextError{Paths: picks}
		}
	}

	tip, err := g.Resolve(ctx, c.Repo, c.Branch)
	if err != nil {
		return PreparedCopy{}, err
	}
	onSource := tip == c.Source
	if !onSource {
		second, _ := g.revParse(ctx, c.Repo, tip+"^2")
		onSource = second == c.Source
	}

	marker, err := g.exec(ctx, c.Repo, call{stdin: []byte(markerMessage), env: slices.Concat(env, markerIdentity)},
		"commit-tree", "--no-gpg-sign", "-p", c.Target, "-p", c.Source, tree)
	if err != nil {
		return PreparedCopy{}, err
	}

	back, _, err := changes.Snapshot(ctx, changes.Opts{Dir: c.Copy, BaseStore: c.Bases, Attributes: c.Target})
	if err != nil {
		return PreparedCopy{}, err
	}

	p := PreparedCopy{Base: changes.Commit{Commit: marker, Tree: tree}, Tip: tip, Files: files, OnSource: onSource,
		Back: back}
	if c.Planned != nil {
		if err := c.Planned(p); err != nil {
			return PreparedCopy{}, err
		}
	}
	if err := g.applyResolution(ctx, c, p, true); err != nil {
		return PreparedCopy{}, err
	}
	return p, nil
}

func (g *Git) ResumeResolution(ctx context.Context, c ResolveCopy, p PreparedCopy) error {
	if !strings.HasPrefix(c.Branch, DeskletPrefix) {
		return fmt.Errorf("%w: %q", ErrBadBranch, c.Branch)
	}
	if !CommitID(c.Target) || !CommitID(c.Source) || !CommitID(p.Base.Commit) || !CommitID(p.Tip) {
		return ErrBadCommit
	}

	unlock := g.lock(c.Repo)
	defer unlock()
	return g.applyResolution(ctx, c, p, false)
}

// a resumed preparation may have written the copy already, so only a fresh one knows it did not
func (g *Git) applyResolution(ctx context.Context, c ResolveCopy, p PreparedCopy, fresh bool) error {
	now, err := g.Resolve(ctx, c.Repo, c.Branch)
	if err != nil {
		return err
	}
	if now != p.Tip {
		moved := fmt.Errorf("%w: %s", ErrMoved, c.Branch)
		if fresh {
			return unchanged(moved)
		}
		return moved
	}
	return g.writeCopy(ctx, c, p.Base.Tree)
}

func (g *Git) storeEnv(ctx context.Context, repo, store string) ([]string, error) {
	if store == "" {
		return nil, errors.New("no base store")
	}
	common, err := g.run(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	objects := filepath.Join(store, "objects")
	if err := os.MkdirAll(objects, 0o700); err != nil {
		return nil, fmt.Errorf("make the base store: %w", err)
	}
	return changes.StoreEnv(objects, filepath.Join(common, "objects")), nil
}

type RestoreCopy struct {
	Repo   string
	Copy   string
	Branch string
	Target string
	Marker string
	Tip    string
	// the files the copy goes back to; empty means the tip's tree
	Back   changes.Commit
	Store  string
	Bases  string
	Moving func(sha string) (done func(moved bool))
}

// also restores a copy whose branch was moved to the resolution marker
func (g *Git) RestoreCopy(ctx context.Context, c RestoreCopy) error {
	if !strings.HasPrefix(c.Branch, DeskletPrefix) {
		return fmt.Errorf("%w: %q", ErrBadBranch, c.Branch)
	}
	if !CommitID(c.Target) || !CommitID(c.Marker) || !CommitID(c.Tip) {
		return ErrBadCommit
	}

	unlock := g.lock(c.Repo)
	defer unlock()
	return g.restore(ctx, c)
}

func (g *Git) restore(ctx context.Context, c RestoreCopy) error {
	now, err := g.Resolve(ctx, c.Repo, c.Branch)
	if err != nil {
		return err
	}
	switch now {
	case c.Tip:
	case c.Marker:
		if err := g.noteMove(ctx, c.Repo, c.Branch, c.Tip, c.Marker, c.Moving); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%w: %s", ErrMoved, c.Branch)
	}
	return g.restoreFiles(ctx, c)
}

func (g *Git) restoreFiles(ctx context.Context, c RestoreCopy) error {
	back := c.Back
	if back.Commit == "" {
		tree, err := g.revParse(ctx, c.Repo, c.Tip+"^{tree}")
		if err != nil {
			return err
		}
		back = changes.Commit{Commit: c.Tip, Tree: tree}
	}
	cp, err := changes.OpenPrivate(ctx, c.Copy, c.Store, c.Target, c.Bases)
	if err != nil {
		return err
	}
	snap, err := cp.Snapshot(ctx)
	if err != nil {
		return err
	}
	if err := verify(ctx, cp, back, snap); err != nil {
		return err
	}
	writes, err := cp.Diff(ctx, snap, back.Tree)
	if err != nil {
		return err
	}
	if err := cp.Write(ctx, writes); err != nil {
		return err
	}
	return g.resetCopy(ctx, TaskCommit{Copy: c.Copy, Branch: c.Branch}, c.Tip)
}

func unchanged(err error) error {
	return fmt.Errorf("%w (%w)", err, ErrCopyUnchanged)
}

func (g *Git) noteMove(ctx context.Context, repo, branch, newSha, oldSha string, moving func(string) func(bool)) error {
	if moving == nil {
		return g.moveRef(ctx, repo, branch, newSha, oldSha)
	}

	done := moving(newSha)
	err := g.moveRef(ctx, repo, branch, newSha, oldSha)
	done(err == nil)
	return err
}

func (g *Git) writeCopy(ctx context.Context, c ResolveCopy, tree string) error {
	cp, err := changes.OpenPrivate(ctx, c.Copy, c.Store, c.Target, c.Bases)
	if err != nil {
		return err
	}
	now, err := cp.Snapshot(ctx)
	if err != nil {
		return err
	}
	sourceTree, err := g.revParse(ctx, c.Repo, c.Source+"^{tree}")
	if err != nil {
		return err
	}
	if err := verify(ctx, cp, changes.Commit{Commit: c.Source, Tree: sourceTree}, tree, now); err != nil {
		return err
	}

	writes, err := cp.Diff(ctx, now, tree)
	if err != nil {
		return err
	}
	return cp.Write(ctx, writes)
}

type ResolvedMerge struct {
	Repo     string
	Copy     string
	Base     changes.Commit
	Reviewed string
	Target   string
	Source   string
	Message  string
	Store    string
	Bases    string
}

// CommitResolution commits the copy's reviewed tree as the merge of target and source; the caller moves the target
func (g *Git) CommitResolution(ctx context.Context, m ResolvedMerge) (string, error) {
	if m.Reviewed == "" {
		return "", ErrChanged
	}
	if !CommitID(m.Target) || !CommitID(m.Source) {
		return "", ErrBadCommit
	}

	unlock := g.lock(m.Repo)
	defer unlock()

	cp, err := changes.OpenPrivate(ctx, m.Copy, m.Store, m.Target, m.Bases)
	if err != nil {
		return "", err
	}
	now, err := cp.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	if now != m.Reviewed {
		return "", ErrChanged
	}

	folder, err := changes.OpenPrivate(ctx, m.Repo, m.Store, m.Target, m.Bases)
	if err != nil {
		return "", err
	}
	if err := verify(ctx, folder, m.Base, m.Reviewed); err != nil {
		return "", err
	}
	agent, err := folder.Diff(ctx, m.Base.Tree, m.Reviewed)
	if err != nil {
		return "", err
	}
	if p := changes.Forbidden(agent); p != "" {
		return "", &ForbiddenError{Path: p}
	}

	who, err := g.committer(ctx, m.Repo)
	if err != nil {
		return "", err
	}
	if err := folder.Export(ctx, m.Reviewed); err != nil {
		return "", err
	}
	return g.writeCommit(ctx, m.Repo, who, m.Reviewed, []string{m.Target, m.Source}, messageText(m.Message))
}

func CommitID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	return strings.Trim(s, "0123456789abcdef") == ""
}
