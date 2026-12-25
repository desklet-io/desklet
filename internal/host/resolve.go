package host

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/display"
	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/gitops"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/proc"
)

const (
	textPickSide    = "Merging into %s conflicts in %s, which needs a side picked by you; the agent resolves only text."
	textResolveCopy = "Could not prepare the copy for resolving the conflicts: %s."
	textRestoreCopy = "Could not put the copy back after the agent's resolution attempt: %s."

	promptMerge = "This copy holds the merge of %s into %s, stopped on conflicts in: %s. Resolve the conflict markers " +
		"in those files and keep the rest of the merge as it is. Do not commit, merge or push: the person reviews " +
		"your resolution and merges it."
)

// prepareMerge is idempotent for its run, so a resumed attempt keeps the agent's work
func (r *runner) prepareMerge(ctx context.Context, cp folders.Copy) error {
	m := r.start.Merge
	task := r.start.Task.ID
	w, ok, err := r.opts.Dir.LoadWorktree(task)
	if err != nil {
		return copyFailure(textResolveCopy, err)
	}
	if !ok {
		if cp.Base == nil {
			return copyFailure(textResolveCopy, errNoCopyRecord)
		}
		w = newWorktree(r.folder.Path, cp)
	}
	if known, err := r.knownSource(w); err != nil {
		return copyFailure(textResolveCopy, err)
	} else if !known {
		return failf(textCommitUnknown)
	}

	store, done, err := scratchDir(r.opts.Dir, "resolve-")
	if err != nil {
		return copyFailure(textResolveCopy, err)
	}
	defer done()

	bases, err := r.opts.Dir.BaseStore(task)
	if err != nil {
		return copyFailure(textResolveCopy, err)
	}

	c := gitops.ResolveCopy{Repo: r.folder.Path, Copy: cp.Path, Branch: cp.Branch, Target: m.TargetSHA,
		Source: m.SourceSHA, Store: store, Bases: bases}
	if p := w.Merge; p != nil && p.Run == r.start.Run && p.Target == m.TargetSHA && p.Source == m.SourceSHA {
		if !p.Ready {
			err := r.opts.Git.ResumeResolution(context.WithoutCancel(ctx), c, gitops.PreparedCopy{Base: p.Base, Tip: p.Tip})
			if err != nil {
				return r.resolveFailed(task, w, err)
			}
			if err := r.markReady(task, w); err != nil {
				return copyFailure(textResolveCopy, err)
			}
		}
		r.merge = w.Merge
		return nil
	}

	c.Planned = func(p gitops.PreparedCopy) error {
		named := fmt.Sprintf(textCommitNamed, m.SourceSHA[:shortSHA])
		if p.OnSource {
			named = cp.Branch
		}
		w.Merge = &hoststate.CopyMerge{Run: r.start.Run, Target: m.TargetSHA, Source: m.SourceSHA, Base: p.Base,
			Files: p.Files, Named: named, Tip: p.Tip, Back: p.Back, Reviewed: w.Reviewed, Tampered: w.Tampered}
		return r.opts.Dir.SaveWorktree(task, w)
	}
	_, err = r.opts.Git.PrepareResolution(context.WithoutCancel(ctx), c)
	var picks *gitops.NotTextError
	switch {
	case errors.As(err, &picks):
		return failf(textPickSide, m.Target, strings.Join(picks.Paths, ", "))
	case err != nil:
		return r.resolveFailed(task, w, err)
	}
	if err := r.markReady(task, w); err != nil {
		return copyFailure(textResolveCopy, err)
	}
	r.merge = w.Merge
	return nil
}

// the source is the commit the host made for the delivery, or the proposed branch's tip its merge-only delivery merged
func (r *runner) knownSource(w hoststate.Worktree) (bool, error) {
	m := r.start.Merge
	if w.Committed != "" && m.SourceSHA == w.Committed && m.Delivery == w.CommittedFor {
		return true, nil
	}
	if !hoststate.ValidID(m.Delivery) {
		return false, nil
	}

	d, ok, err := r.opts.Dir.LoadDelivery(m.Delivery)
	if err != nil {
		return false, err
	}
	return ok && d.Task == r.start.Task.ID && !d.Commit && d.Conflict != nil && d.Conflict.Source == m.SourceSHA, nil
}

func (r *runner) mergeAttributes() string {
	if r.merge == nil {
		return ""
	}
	return r.merge.Target
}

func (r *runner) markReady(task string, w hoststate.Worktree) error {
	w.Merge.Ready = true
	return r.opts.Dir.SaveWorktree(task, w)
}

// a copy that never took in the merge, or was put back, must not send a later restore after a moved branch
func (r *runner) resolveFailed(task string, w hoststate.Worktree, err error) error {
	if errors.Is(err, gitops.ErrCopyUnchanged) && w.Merge != nil {
		w.Reviewed, w.Tampered, w.Merge = w.Merge.Reviewed, w.Merge.Tampered, nil
		if serr := r.opts.Dir.SaveWorktree(task, w); serr != nil {
			return copyFailure(textResolveCopy, serr)
		}
	}
	return copyFailure(textResolveCopy, err)
}

func copyFailure(format string, err error) error {
	return failf(format, clip(err.Error(), maxWorktreeText))
}

// restoreCopy puts back a copy prepared for a resolution attempt other than keep's, so nothing else takes in the merge
func restoreCopy(ctx context.Context, git *gitops.Git, dir *hoststate.Dir, refs *hostRefs, task, keep string) error {
	w, ok, err := dir.LoadWorktree(task)
	if err != nil {
		return copyFailure(textRestoreCopy, err)
	}
	if !ok || w.Merge == nil || w.Merge.Run == keep {
		return nil
	}
	if proc.SameBoot(w.LeftoverBoot) {
		return failf(folders.TextUnavailable)
	}

	store, done, err := scratchDir(dir, "restore-")
	if err != nil {
		return copyFailure(textRestoreCopy, err)
	}
	defer done()
	bases, err := dir.BaseStore(task)
	if err != nil {
		return copyFailure(textRestoreCopy, err)
	}

	rc := gitops.RestoreCopy{Repo: w.Folder, Copy: w.Path, Branch: w.Branch, Target: w.Merge.Target,
		Marker: w.Merge.Base.Commit, Tip: w.Merge.Tip, Back: w.Merge.Back, Store: store, Bases: bases,
		Moving: func(sha string) func(bool) { return refs.wrote(w.Folder, headsRef+w.Branch, sha) }}
	err = git.RestoreCopy(context.WithoutCancel(ctx), rc)
	if err != nil {
		return copyFailure(textRestoreCopy, err)
	}

	w.Reviewed, w.Tampered, w.Merge = w.Merge.Reviewed, w.Merge.Tampered, nil
	if err := dir.SaveWorktree(task, w); err != nil {
		return copyFailure(textRestoreCopy, err)
	}
	return nil
}

func newWorktree(folder string, cp folders.Copy) hoststate.Worktree {
	return hoststate.Worktree{Folder: folder, Path: cp.Path, Branch: cp.Branch,
		Base: changes.Commit{Commit: cp.Base.Commit, Tree: cp.Base.Tree}, Start: cp.Base.Start, Tip: cp.Base.Start,
		Snapshot: cp.Base.Snapshot, BaseBranch: cp.Base.Branch, CreatedAt: time.Now().UTC()}
}

func (r *runner) copyPrompt() string {
	switch {
	case r.merge != nil:
		return fmt.Sprintf(promptMerge, r.merge.Named, display.OneLine(r.start.Merge.Target), strings.Join(r.merge.Files, ", "))
	case r.rec.Branch != "" && len(r.linked) > 0:
		return fmt.Sprintf(promptCopy, r.rec.Branch) + "\n" + promptTarget + "\n" +
			fmt.Sprintf(promptLinked, strings.Join(r.linked, ", "))
	case r.rec.Branch != "":
		return fmt.Sprintf(promptCopy, r.rec.Branch) + "\n" + promptTarget
	}
	return ""
}

func (s *Supervisor) resolvedMerge(ctx context.Context, d hoststate.Delivery, source, message string) (old, sha string,
	err error) {
	w, recorded, err := s.opts.Dir.LoadWorktree(d.Task)
	if err != nil {
		return "", "", err
	}
	cp, live, err := folders.Existing(ctx, d.Folder, d.Task)
	if err != nil {
		return "", "", err
	}
	switch {
	case !live:
		return "", "", failText(nil, textCopyGone, s.hostName())
	case !recorded || w.Merge == nil || w.Merge.Run != d.Resolution.Run || w.Reviewed == "" ||
		proc.SameBoot(w.LeftoverBoot):
		return "", "", failText(nil, folders.TextUnavailable)
	case w.Tampered:
		return "", "", failText(nil, folders.TextTampered)
	}

	tip, err := s.opts.Git.Resolve(ctx, d.Folder, d.Target)
	if err != nil {
		return "", "", err
	}
	if tip != w.Merge.Target || source != w.Merge.Source {
		return "", "", failText(nil, stepErrorStale)
	}

	store, done, err := s.scratch("deliver-")
	if err != nil {
		return "", "", err
	}
	defer done()
	bases, err := s.opts.Dir.BaseStore(d.Task)
	if err != nil {
		return "", "", err
	}

	sha, err = s.opts.Git.CommitResolution(ctx, gitops.ResolvedMerge{Repo: d.Folder, Copy: cp.Path, Base: w.Merge.Base,
		Reviewed: w.Reviewed, Target: tip, Source: source, Message: message, Store: store, Bases: bases})
	return tip, sha, s.commitError(d, err)
}
