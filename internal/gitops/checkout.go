package gitops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/desklet-io/desklet/internal/changes"
)

var ErrOpenElsewhere = errors.New("the branch is checked out in another worktree")

type TouchedError struct{ Paths []string }

func (e *TouchedError) Error() string {
	return "the folder has changes in files the merge writes: " + strings.Join(e.Paths, ", ")
}

type Move struct {
	Repo   string
	Branch string
	New    string
	Old    string
	Store  string
}

// MoveRef moves the branch by compare-and-swap, bringing the main folder's files along when it is checked out there
func (g *Git) MoveRef(ctx context.Context, m Move) error {
	unlock := g.lock(m.Repo)
	defer unlock()

	path, main, err := g.checkedOut(ctx, m.Repo, m.Branch)
	if err != nil {
		return err
	}
	if path != "" && !main {
		return fmt.Errorf("%w: %s", ErrOpenElsewhere, path)
	}
	if !main {
		return g.moveRef(ctx, m.Repo, m.Branch, m.New, m.Old)
	}
	return g.updateCheckout(ctx, m)
}

func (g *Git) moveRef(ctx context.Context, repo, branch, newSha, oldSha string) error {
	if _, err := g.run(ctx, repo, "update-ref", "--end-of-options", headsPrefix+branch, newSha, oldSha); err != nil {
		if now, rerr := g.Resolve(ctx, repo, branch); rerr == nil && now != oldSha {
			return fmt.Errorf("%w: %s", ErrMoved, branch)
		}
		return err
	}
	return nil
}

// updateCheckout writes the files through Apply's checked path, never read-tree -u, which overwrites ignored files
func (g *Git) updateCheckout(ctx context.Context, m Move) error {
	if tip, err := g.Resolve(ctx, m.Repo, m.Branch); err != nil {
		return err
	} else if tip != m.Old {
		return fmt.Errorf("%w: %s", ErrMoved, m.Branch)
	}

	p, writes, err := g.checkoutPlan(ctx, m)
	if err != nil {
		return err
	}

	if err := p.Write(ctx, writes); err != nil {
		return err
	}
	if err := g.setIndex(ctx, m.Repo, writes, false); err != nil {
		return errors.Join(err, p.Restore(ctx, writes))
	}
	if err := g.moveRef(ctx, m.Repo, m.Branch, m.New, m.Old); err != nil {
		return errors.Join(err, g.setIndex(ctx, m.Repo, writes, true), p.Restore(ctx, writes))
	}
	return nil
}

func (g *Git) checkoutPlan(ctx context.Context, m Move) (*changes.Private, []changes.Change, error) {
	p, err := changes.OpenPrivate(ctx, m.Repo, m.Store, m.Old)
	if err != nil {
		return nil, nil, err
	}
	oldTree, err := g.revParse(ctx, m.Repo, m.Old+"^{tree}")
	if err != nil {
		return nil, nil, err
	}
	newTree, err := g.revParse(ctx, m.Repo, m.New+"^{tree}")
	if err != nil {
		return nil, nil, err
	}
	files, err := p.Snapshot(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := verify(ctx, p, changes.Commit{Commit: m.Old, Tree: oldTree}, newTree, files); err != nil {
		return nil, nil, err
	}

	writes, err := p.Diff(ctx, oldTree, newTree)
	if err != nil {
		return nil, nil, err
	}
	if in := changes.Obstacles(m.Repo, writes); len(in) > 0 {
		return nil, nil, &TouchedError{Paths: in}
	}

	edited, err := p.Diff(ctx, oldTree, files)
	if err != nil {
		return nil, nil, err
	}
	staged, err := g.run(ctx, m.Repo, "diff-index", "--cached", "--no-renames", "--name-only", "-z", "--end-of-options",
		m.Old)
	if err != nil {
		return nil, nil, err
	}
	changed := strings.Split(staged, "\x00")
	for _, c := range edited {
		changed = append(changed, c.Path)
	}

	var touched []string
	for _, c := range writes {
		if slices.Contains(changed, c.Path) && !slices.Contains(touched, c.Path) {
			touched = append(touched, c.Path)
		}
	}
	if len(touched) > 0 {
		return nil, nil, &TouchedError{Paths: touched}
	}
	return p, writes, nil
}

func (g *Git) setIndex(ctx context.Context, repo string, list []changes.Change, old bool) error {
	var info bytes.Buffer
	for _, c := range list {
		mode, id := c.NewMode, c.NewID
		if old {
			mode, id = c.OldMode, c.OldID
		}
		if mode == "" {
			mode, id = "0", strings.Repeat("0", max(len(c.OldID), len(c.NewID)))
		}
		fmt.Fprintf(&info, "%s %s\t%s\x00", mode, id, c.Path)
	}
	_, err := g.exec(ctx, repo, call{stdin: info.Bytes()}, "update-index", "-z", "--index-info")
	return err
}
