package gitops

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

const (
	headsPrefix     = "refs/heads/"
	DeskletPrefix   = "desklet/"
	configNoSection = 128
)

var (
	ErrBadBranch  = errors.New("not a valid branch name")
	ErrNoBranch   = errors.New("no such branch")
	ErrExists     = errors.New("the branch already exists")
	ErrMoved      = errors.New("the branch has moved")
	ErrNotMerged  = errors.New("the branch is not merged")
	ErrCheckedOut = errors.New("the branch is checked out")
)

// case-insensitive: on macOS and Windows Desklet/x and desklet/x are the same ref file
func deskletBranch(name string) bool {
	return len(name) >= len(DeskletPrefix) && strings.EqualFold(name[:len(DeskletPrefix)], DeskletPrefix)
}

func (g *Git) ValidBranch(ctx context.Context, name string) error {
	if name == "" || name == "HEAD" || name == "@" || strings.HasPrefix(name, "-") || strings.HasPrefix(name, "refs/") ||
		deskletBranch(name) {
		return fmt.Errorf("%w: %q", ErrBadBranch, name)
	}

	// --end-of-options makes check-ref-format fail; a leading dash is refused above
	out, err := g.run(ctx, "", "check-ref-format", "--branch", name)
	if err != nil || out != name {
		return fmt.Errorf("%w: %q", ErrBadBranch, name)
	}
	return nil
}

func (g *Git) Resolve(ctx context.Context, repo, branch string) (string, error) {
	sha, typ, err := g.listed(ctx, repo, headsPrefix+branch)
	if err != nil {
		return "", err
	}
	if sha == "" || typ != "commit" {
		return "", fmt.Errorf("%w: %s", ErrNoBranch, branch)
	}
	return sha, nil
}

func (g *Git) RefAt(ctx context.Context, repo, ref string) (string, error) {
	sha, _, err := g.listed(ctx, repo, ref)
	return sha, err
}

// on macOS and Windows rev-parse reads refs/heads/Master from the file of master; for-each-ref names a ref as stored
func (g *Git) listed(ctx context.Context, repo, ref string) (sha, typ string, err error) {
	out, err := g.run(ctx, repo, "for-each-ref", "--format=%(objectname) %(objecttype) %(refname)", ref)
	if err != nil {
		return "", "", err
	}

	for line := range strings.Lines(out) {
		sha, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		typ, name, _ := strings.Cut(rest, " ")
		if name == ref {
			return sha, typ, nil
		}
	}
	return "", "", nil
}

// on macOS and Windows Master is the ref file of master, and Feature/x lands in the folder of feature/y
func caseTwins(a, b string) bool {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	for i := range min(len(as), len(bs)) {
		if as[i] != bs[i] {
			return strings.EqualFold(as[i], bs[i])
		}
	}
	return false
}

func (g *Git) hasCaseTwin(ctx context.Context, repo, name string) (bool, error) {
	out, err := g.run(ctx, repo, "for-each-ref", "--format=%(refname)", headsPrefix)
	if err != nil {
		return false, err
	}

	for line := range strings.Lines(out) {
		if caseTwins(name, strings.TrimPrefix(strings.TrimSpace(line), headsPrefix)) {
			return true, nil
		}
	}
	return false, nil
}

func (g *Git) Holds(ctx context.Context, repo, branch, sha string) (bool, error) {
	tip, err := g.Resolve(ctx, repo, branch)
	if err != nil {
		return false, err
	}
	return g.ancestor(ctx, repo, sha, tip)
}

func (g *Git) createBranch(ctx context.Context, repo, name, sha string) error {
	tip, err := g.Resolve(ctx, repo, name)
	if err == nil && tip == sha {
		return nil
	}
	if err == nil {
		return fmt.Errorf("%w: %s", ErrExists, name)
	}
	if !errors.Is(err, ErrNoBranch) {
		return err
	}

	if twin, err := g.hasCaseTwin(ctx, repo, name); err != nil {
		return err
	} else if twin {
		return fmt.Errorf("%w: %s", ErrExists, name)
	}
	if wt, err := g.CheckedOut(ctx, repo, name); err != nil {
		return err
	} else if wt != "" {
		return fmt.Errorf("%w: %s", ErrExists, name)
	}

	if _, err := g.run(ctx, repo, "update-ref", "--end-of-options", headsPrefix+name, sha, ""); err != nil {
		if tip, rerr := g.Resolve(ctx, repo, name); rerr == nil && tip != sha {
			return fmt.Errorf("%w: %s", ErrExists, name)
		}
		return err
	}
	return nil
}

func (g *Git) DeleteBranch(ctx context.Context, repo, name, sha, target string) error {
	if deskletBranch(name) {
		return fmt.Errorf("%w: %q", ErrBadBranch, name)
	}
	if name == target {
		return fmt.Errorf("%w: %s into itself", ErrNotMerged, name)
	}

	unlock := g.lock(repo)
	defer unlock()

	tip, err := g.Resolve(ctx, repo, name)
	if errors.Is(err, ErrNoBranch) {
		return g.dropBranchConfig(ctx, repo, name)
	}
	if err != nil {
		return err
	}
	if tip != sha {
		return fmt.Errorf("%w: %s", ErrMoved, name)
	}

	merged, err := g.Holds(ctx, repo, target, sha)
	if errors.Is(err, ErrNoBranch) || err == nil && !merged {
		return fmt.Errorf("%w: %s into %s", ErrNotMerged, name, target)
	}
	if err != nil {
		return err
	}

	if wt, err := g.CheckedOut(ctx, repo, name); err != nil {
		return err
	} else if wt != "" {
		return fmt.Errorf("%w: %s in %s", ErrCheckedOut, name, wt)
	}

	if _, err := g.run(ctx, repo, "update-ref", "-d", "--end-of-options", headsPrefix+name, sha); err != nil {
		now, rerr := g.Resolve(ctx, repo, name)
		switch {
		case errors.Is(rerr, ErrNoBranch):
			return g.dropBranchConfig(ctx, repo, name)
		case rerr == nil && now != sha:
			return fmt.Errorf("%w: %s", ErrMoved, name)
		}
		return err
	}
	return g.dropBranchConfig(ctx, repo, name)
}

// a branch recreated under the name would otherwise inherit the deleted one's upstream
func (g *Git) dropBranchConfig(ctx context.Context, repo, name string) error {
	_, err := g.run(ctx, repo, "config", "--remove-section", "branch."+name)
	if exitCode(err) == configNoSection {
		return nil
	}
	return err
}
