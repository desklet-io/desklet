package gitops

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/desklet-io/desklet/internal/changes"
)

var (
	ErrChanged    = errors.New("the copy changed after the review")
	ErrTampered   = errors.New("an object does not match what git stored")
	ErrNoIdentity = errors.New("the folder has no git user.name or user.email")
	ErrSigning    = errors.New("the signing program did not finish in time")
)

type ForbiddenError struct{ Path string }

func (e *ForbiddenError) Error() string {
	return "the change touches " + e.Path + ", which is never committed"
}

type OverlapError struct{ Paths []string }

func (e *OverlapError) Error() string {
	return "the change touches files with uncommitted edits in the folder: " + strings.Join(e.Paths, ", ")
}

type TaskCommit struct {
	Repo   string
	Copy   string
	Branch string
	Base   changes.Commit
	// the base is a commit of the folder's uncommitted files on top of its HEAD
	Snapshot bool
	// empty when the snapshot commit is in the repository; its first parent is the start
	Start     string
	BaseStore string
	Reviewed  string
	Message   string
	Store     string
	// the commit an earlier attempt made; the branch at it means the commit is done
	Made string
	// called with the new commit before the branch moves to it; an error leaves the branch where it was
	Record func(sha string) error
}

type commitPlan struct {
	parent, tree string
}

func (g *Git) Commit(ctx context.Context, c TaskCommit) (string, error) {
	if !strings.HasPrefix(c.Branch, DeskletPrefix) {
		return "", fmt.Errorf("%w: %q", ErrBadBranch, c.Branch)
	}
	if c.Reviewed == "" {
		return "", ErrChanged
	}
	unlock := g.lock(c.Repo)
	defer unlock()

	folder, plan, err := g.planCommit(ctx, c)
	if err != nil {
		return "", err
	}

	tip, err := g.Resolve(ctx, c.Repo, c.Branch)
	if err != nil && !errors.Is(err, ErrNoBranch) {
		return "", err
	}
	if tip != "" && tip == c.Made {
		return tip, g.resetCopy(ctx, c, tip)
	}

	who, err := g.committer(ctx, c.Repo)
	if err != nil {
		return "", err
	}
	if err := folder.Export(ctx, plan.tree); err != nil {
		return "", err
	}
	sha, err := g.writeCommit(ctx, c.Repo, who, plan.tree, []string{plan.parent}, messageText(c.Message))
	if err != nil {
		return "", err
	}
	if c.Record != nil {
		if err := c.Record(sha); err != nil {
			return "", err
		}
	}

	if _, err := g.run(ctx, c.Repo, "update-ref", "--end-of-options", headsPrefix+c.Branch, sha, tip); err != nil {
		if now, rerr := g.Resolve(ctx, c.Repo, c.Branch); rerr == nil && now != tip {
			return "", fmt.Errorf("%w: %s", ErrMoved, c.Branch)
		}
		return "", err
	}
	return sha, g.resetCopy(ctx, c, sha)
}

func (g *Git) planCommit(ctx context.Context, c TaskCommit) (*changes.Private, commitPlan, error) {
	cp, err := changes.OpenPrivate(ctx, c.Copy, c.Store, c.Base.Tree, c.BaseStore)
	if err != nil {
		return nil, commitPlan{}, err
	}
	now, err := cp.Snapshot(ctx)
	if err != nil {
		return nil, commitPlan{}, err
	}
	if now != c.Reviewed {
		return nil, commitPlan{}, ErrChanged
	}

	folder, err := changes.OpenPrivate(ctx, c.Repo, c.Store, c.Base.Tree, c.BaseStore)
	if err != nil {
		return nil, commitPlan{}, err
	}
	plan := commitPlan{parent: c.Base.Commit, tree: c.Reviewed}
	trees := []string{c.Reviewed}
	var parentTree string
	if c.Snapshot {
		plan.parent = c.Start
		if plan.parent == "" {
			plan.parent, err = g.revParse(ctx, c.Repo, c.Base.Commit+"^1")
		}
		if err != nil {
			return nil, commitPlan{}, err
		}
		if parentTree, err = g.revParse(ctx, c.Repo, plan.parent+"^{tree}"); err != nil {
			return nil, commitPlan{}, err
		}
		trees = append(trees, parentTree)
	}
	if err := verify(ctx, folder, c.Base, trees...); err != nil {
		return nil, commitPlan{}, err
	}

	agent, err := folder.Diff(ctx, c.Base.Tree, c.Reviewed)
	if err != nil {
		return nil, commitPlan{}, err
	}
	if p := changes.Forbidden(agent); p != "" {
		return nil, commitPlan{}, &ForbiddenError{Path: p}
	}

	if c.Snapshot {
		plan, err = g.overSnapshot(ctx, folder, c, plan.parent, parentTree)
	}
	return folder, plan, err
}

func verify(ctx context.Context, p *changes.Private, base changes.Commit, trees ...string) error {
	bad, err := p.Verify(ctx, base, trees...)
	if err != nil {
		return err
	}
	if len(bad) > 0 {
		return fmt.Errorf("%w: %s", ErrTampered, bad[0].Object)
	}
	return nil
}

// overSnapshot keeps the agent's change and drops the person's uncommitted edits the snapshot commit carried
func (g *Git) overSnapshot(ctx context.Context, p *changes.Private, c TaskCommit, parent, parentTree string) (commitPlan,
	error) {
	theirs, err := p.Commit(ctx, c.Reviewed, c.Base.Commit)
	if err != nil {
		return commitPlan{}, err
	}
	tree, conflicts, err := g.mergeOnto(ctx, p, c.Base.Commit, parentTree, theirs)
	if err != nil {
		return commitPlan{}, err
	}
	if len(conflicts) == 0 {
		return commitPlan{parent: parent, tree: tree}, nil
	}

	head, err := g.revParse(ctx, c.Repo, "HEAD")
	if err != nil {
		return commitPlan{}, err
	}
	if head == parent {
		return commitPlan{}, &OverlapError{Paths: conflicts}
	}
	headTree, err := g.revParse(ctx, c.Repo, head+"^{tree}")
	if err != nil {
		return commitPlan{}, err
	}
	if err := verify(ctx, p, c.Base, headTree); err != nil {
		return commitPlan{}, err
	}
	tree, again, err := g.mergeOnto(ctx, p, c.Base.Commit, headTree, theirs)
	if err != nil {
		return commitPlan{}, err
	}
	if len(again) > 0 {
		return commitPlan{}, &OverlapError{Paths: again}
	}
	return commitPlan{parent: head, tree: tree}, nil
}

func (g *Git) mergeOnto(ctx context.Context, p *changes.Private, base, oursTree, theirs string) (tree string,
	conflicts []string, err error) {
	ours, err := p.Commit(ctx, oursTree, base)
	if err != nil {
		return "", nil, err
	}
	return p.Merge(ctx, base, ours, theirs)
}

func messageText(m string) string {
	return strings.TrimRight(m, "\n") + "\n"
}

type committer struct {
	env  []string
	sign string
}

func (g *Git) committer(ctx context.Context, repo string) (committer, error) {
	env, err := g.identity(ctx, repo)
	if err != nil {
		return committer{}, err
	}
	sign, err := g.signing(ctx, repo)
	if err != nil {
		return committer{}, err
	}
	return committer{env: env, sign: sign}, nil
}

func (g *Git) commitTree(ctx context.Context, repo, tree string, parents []string, message string) (string, error) {
	who, err := g.committer(ctx, repo)
	if err != nil {
		return "", err
	}
	return g.writeCommit(ctx, repo, who, tree, parents, message)
}

func (g *Git) writeCommit(ctx context.Context, repo string, who committer, tree string, parents []string,
	message string) (string, error) {
	args := make([]string, 0, 3+2*len(parents))
	args = append(args, "commit-tree", who.sign)
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	out, err := g.exec(ctx, repo, call{stdin: []byte(message), env: who.env}, append(args, tree)...)
	if err != nil && who.sign != "--no-gpg-sign" && errors.Is(err, context.DeadlineExceeded) {
		return "", ErrSigning
	}
	if err != nil {
		return "", err
	}
	return out, nil
}

func (g *Git) identity(ctx context.Context, repo string) ([]string, error) {
	name, err := g.config(ctx, repo, "user.name")
	if err != nil {
		return nil, err
	}
	email, err := g.config(ctx, repo, "user.email")
	if err != nil {
		return nil, err
	}
	if name == "" || email == "" {
		return nil, ErrNoIdentity
	}
	return []string{"GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + email,
		"GIT_COMMITTER_NAME=" + name, "GIT_COMMITTER_EMAIL=" + email}, nil
}

// commit-tree ignores commit.gpgSign, so the folder's choice is passed explicitly
func (g *Git) signing(ctx context.Context, repo string) (string, error) {
	on, err := g.config(ctx, repo, "--type=bool", "commit.gpgSign")
	if err != nil || on != "true" {
		return "--no-gpg-sign", err
	}
	key, err := g.config(ctx, repo, "user.signingKey")
	if err != nil {
		return "", err
	}
	return "-S" + key, nil
}

func (g *Git) config(ctx context.Context, repo string, args ...string) (string, error) {
	out, err := g.run(ctx, repo, append([]string{"config", "--get"}, args...)...)
	if exitCode(err) == 1 {
		return "", nil
	}
	return out, err
}

func (g *Git) revParse(ctx context.Context, repo, rev string) (string, error) {
	return g.run(ctx, repo, "rev-parse", "--verify", "-q", "--end-of-options", rev)
}

func (g *Git) resetCopy(ctx context.Context, c TaskCommit, sha string) error {
	head, err := g.run(ctx, c.Copy, "symbolic-ref", "-q", "HEAD")
	if exitCode(err) == 1 {
		return nil
	}
	if err != nil {
		return err
	}
	if head != headsPrefix+c.Branch {
		return nil
	}
	_, err = g.run(ctx, c.Copy, "read-tree", "--end-of-options", sha)
	return err
}
