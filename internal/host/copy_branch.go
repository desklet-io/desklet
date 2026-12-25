package host

import (
	"context"
	"fmt"

	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/gitops"
)

const (
	textSwitchedBack = "%s switched to %s; Desklet put it back on the task's branch."
	textMovedBack    = "%s moved the task's branch; Desklet put it back."
	textCommitNamed  = "commit %s"
)

func (r *runner) noteBranchTip(ctx context.Context, made *folders.Base) {
	if r.rec.Worktree == "" {
		return
	}

	if made != nil {
		r.branchTip = made.Start
		return
	}

	if w, ok, err := r.opts.Dir.LoadWorktree(r.start.Task.ID); err == nil && ok && w.Tip != "" {
		r.branchTip = w.Tip
		return
	}

	tip, err := r.opts.Git.Resolve(ctx, r.folder.Path, r.rec.Branch)
	if err != nil {
		r.log.Warn("could not read the copy's branch", "err", err)
		return
	}
	r.branchTip = tip
}

// keepBranch undoes an agent's checkout in the copy or move of the task branch; a delivery commit is a tip to keep
func (r *runner) keepBranch(ctx context.Context) {
	if r.rec.Worktree == "" || r.branchTip == "" {
		return
	}

	tips := []string{r.branchTip}
	if w, ok, err := r.opts.Dir.LoadWorktree(r.start.Task.ID); err == nil && ok && w.Committed != "" {
		tips = append(tips, w.Committed)
	}

	kept, err := r.opts.Git.KeepBranch(context.WithoutCancel(ctx), gitops.KeepBranch{
		Repo: r.folder.Path, Copy: r.rec.Worktree, Branch: r.rec.Branch, Tips: tips,
		Moving: func(sha string) func(bool) { return r.opts.Refs.wrote(r.folder.Path, headsRef+r.rec.Branch, sha) },
	})
	if err != nil {
		r.log.Warn("could not put the copy back on its branch", "err", err)
		return
	}
	r.branchTip = kept.Tip

	name := r.rt.Spec.Name
	if kept.Left != "" {
		left := kept.Left
		if kept.Detached {
			left = fmt.Sprintf(textCommitNamed, left[:min(len(left), shortSHA)])
		}
		r.events.error(fmt.Sprintf(textSwitchedBack, name, left))
		r.noteGitChanges([]string{"HEAD"})
	}
	if kept.Moved {
		if kept.Left == "" {
			r.events.error(fmt.Sprintf(textMovedBack, name))
		}
		r.noteGitChanges([]string{headsRef + r.rec.Branch})
	}
}
