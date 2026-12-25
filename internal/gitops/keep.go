package gitops

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

type KeepBranch struct {
	Repo   string
	Copy   string
	Branch string
	// the tips the branch may stand at; a branch elsewhere goes back to the first
	Tips   []string
	Moving func(sha string) (done func(moved bool))
}

type KeptBranch struct {
	Tip string
	// the branch HEAD named, or the commit of a detached HEAD, when it was not Branch
	Left     string
	Detached bool
	Moved    bool
}

// KeepBranch puts the copy back on its branch at a known tip; the copy's files stay, its index follows the tip
func (g *Git) KeepBranch(ctx context.Context, k KeepBranch) (KeptBranch, error) {
	if !strings.HasPrefix(k.Branch, DeskletPrefix) {
		return KeptBranch{}, fmt.Errorf("%w: %q", ErrBadBranch, k.Branch)
	}
	if len(k.Tips) == 0 || !CommitID(k.Tips[0]) {
		return KeptBranch{}, ErrBadCommit
	}

	unlock := g.lock(k.Repo)
	defer unlock()

	tip, err := g.Resolve(ctx, k.Repo, k.Branch)
	if err != nil && !errors.Is(err, ErrNoBranch) {
		return KeptBranch{}, err
	}

	kept := KeptBranch{Tip: tip}
	if !slices.Contains(k.Tips, tip) {
		if err := g.noteMove(ctx, k.Repo, k.Branch, k.Tips[0], tip, k.Moving); err != nil {
			return KeptBranch{}, err
		}
		kept.Tip, kept.Moved = k.Tips[0], true
	}

	head, err := g.run(ctx, k.Copy, "symbolic-ref", "-q", "HEAD")
	switch {
	case exitCode(err) == 1:
		if kept.Left, err = g.revParse(ctx, k.Copy, "HEAD"); err != nil {
			return KeptBranch{}, err
		}
		kept.Detached = true
	case err != nil:
		return KeptBranch{}, err
	case head != headsPrefix+k.Branch:
		kept.Left = strings.TrimPrefix(head, headsPrefix)
	}

	if kept.Left != "" {
		if _, err := g.run(ctx, k.Copy, "symbolic-ref", "HEAD", headsPrefix+k.Branch); err != nil {
			return KeptBranch{}, err
		}
	}
	if kept.Left != "" || kept.Moved {
		if _, err := g.run(ctx, k.Copy, "read-tree", "--end-of-options", kept.Tip); err != nil {
			return KeptBranch{}, err
		}
	}
	return kept, nil
}
