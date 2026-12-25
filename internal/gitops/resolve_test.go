package gitops

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/folders/gittest"
)

func resolveRepo(t *testing.T) (repo, cp, target, source string) {
	t.Helper()

	repo = mergeRepo(t)
	gittest.Write(t, repo, map[string]string{"a.txt": "base\n", "gone.txt": "old\n", "d/x.txt": "x\n", "d/y.txt": "y\n"})
	gittest.Commit(t, repo, "base")
	target = onBranch(t, repo, "release", "master", map[string]string{"a.txt": "target\n", "d/x.txt": "x2\n"}, "gone.txt")
	source = onBranch(t, repo, taskBranch, "master", map[string]string{"a.txt": "agent\n", "d/y.txt": "y2\n"})

	cp = filepath.Join(repo, ".desklet", "worktrees", "tsk_1")
	gittest.Run(t, repo, "worktree", "add", "-q", cp, taskBranch)
	gittest.Write(t, cp, map[string]string{"mine.txt": "only in the snapshot\n"})
	return repo, cp, target, source
}

func snapshotTree(t *testing.T, dir string) string {
	t.Helper()
	p, err := changes.OpenPrivate(t.Context(), dir, t.TempDir(), "")
	require.NoError(t, err)
	tree, err := p.Snapshot(t.Context())
	require.NoError(t, err)
	return tree
}

func TestGit_PrepareResolution(t *testing.T) {
	t.Parallel()
	g := New(Opts{})

	t.Run("the copy holds the merge with markers and the reviewed tree becomes the merge commit", func(t *testing.T) {
		t.Parallel()
		repo, cp, target, source := resolveRepo(t)
		objects, refs := gittest.Objects(t, repo), gittest.Run(t, repo, "for-each-ref")
		bases := t.TempDir()

		p, err := g.PrepareResolution(t.Context(), ResolveCopy{Repo: repo, Copy: cp, Branch: taskBranch, Target: target,
			Source: source, Store: t.TempDir(), Bases: bases})
		require.NoError(t, err)
		assert.Equal(t, []string{"a.txt"}, p.Files)
		assert.True(t, p.OnSource)
		assert.Equal(t, objects, gittest.Objects(t, repo), "the marker and the merge result stay in the base store")
		assert.Equal(t, refs, gittest.Run(t, repo, "for-each-ref"), "the copy's branch stays at its tip")
		assert.Equal(t, target+"\n"+source,
			gittest.RunStored(t, repo, bases, "rev-parse", p.Base.Commit+"^1", p.Base.Commit+"^2"))

		data, err := os.ReadFile(filepath.Join(cp, "a.txt"))
		require.NoError(t, err)
		assert.Contains(t, string(data), "<<<<<<<")
		assert.NoFileExists(t, filepath.Join(cp, "gone.txt"), "a path the target deleted is gone")
		assert.NoFileExists(t, filepath.Join(cp, "mine.txt"), "a file only the copy held is not in the result")
		assert.Equal(t, p.Base.Tree, snapshotTree(t, cp), "the change base is what the copy holds")
		assert.Empty(t, gittest.Run(t, cp, "diff", "--cached", "--name-only"), "the copy's index stays at its branch")

		gittest.Write(t, cp, map[string]string{"a.txt": "resolved\n"})
		reviewed := snapshotTree(t, cp)
		sha, err := g.CommitResolution(t.Context(), ResolvedMerge{Repo: repo, Copy: cp, Base: p.Base, Reviewed: reviewed,
			Target: target, Source: source, Message: "Merge the notes", Store: t.TempDir(), Bases: bases})
		require.NoError(t, err)
		assert.Equal(t, reviewed, gittest.Run(t, repo, "rev-parse", sha+"^{tree}"))
		assert.Equal(t, target+" "+source+"|Merge the notes", gittest.Run(t, repo, "show", "-s", "--format=%P|%B", sha))
		assert.Equal(t, target, gittest.Run(t, repo, "rev-parse", "release"), "the caller moves the target")
		assert.Error(t, exec.Command("git", "-C", repo, "cat-file", "-e", p.Base.Commit).Run(),
			"the merge commit does not carry the marker into the repository")
	})

	t.Run("a restore puts the copy back to its files at the tip", func(t *testing.T) {
		t.Parallel()
		repo, cp, target, source := resolveRepo(t)
		bases := t.TempDir()
		p, err := g.PrepareResolution(t.Context(), ResolveCopy{Repo: repo, Copy: cp, Branch: taskBranch, Target: target,
			Source: source, Store: t.TempDir(), Bases: bases})
		require.NoError(t, err)
		assert.Equal(t, source, p.Tip)
		gittest.Write(t, cp, map[string]string{"a.txt": "resolved\n"})

		var moves []string
		rc := RestoreCopy{Repo: repo, Copy: cp, Branch: taskBranch, Target: target, Marker: p.Base.Commit, Tip: p.Tip,
			Store: t.TempDir(), Bases: bases, Moving: func(sha string) func(bool) {
				moves = append(moves, sha)
				return func(bool) {}
			}}
		require.NoError(t, g.RestoreCopy(t.Context(), rc))
		assert.Empty(t, moves, "a branch the preparation never moved is not moved back")
		assert.Equal(t, source, gittest.Run(t, repo, "rev-parse", taskBranch))
		assert.Equal(t, gittest.Run(t, repo, "rev-parse", source+"^{tree}"), snapshotTree(t, cp),
			"the target's changes and the attempt are gone from the copy")
		assert.Empty(t, gittest.Run(t, cp, "status", "--porcelain"))
		require.NoError(t, g.RestoreCopy(t.Context(), rc), "a repeat after a crash finishes the restore")

		gittest.Run(t, repo, "update-ref", "refs/heads/"+taskBranch, target)
		require.ErrorIs(t, g.RestoreCopy(t.Context(), rc), ErrMoved, "a branch moved elsewhere is not reset")
	})

	t.Run("a restore puts back the uncommitted files the copy started with", func(t *testing.T) {
		t.Parallel()
		repo, cp, target, source := resolveRepo(t)
		bases := t.TempDir()
		before := snapshotTree(t, cp)
		p, err := g.PrepareResolution(t.Context(), ResolveCopy{Repo: repo, Copy: cp, Branch: taskBranch, Target: target,
			Source: source, Store: t.TempDir(), Bases: bases})
		require.NoError(t, err)
		assert.Equal(t, before, p.Back.Tree, "the preparation records the copy's files, not the tip's tree")

		require.NoError(t, g.RestoreCopy(t.Context(), RestoreCopy{Repo: repo, Copy: cp, Branch: taskBranch, Target: target,
			Marker: p.Base.Commit, Tip: p.Tip, Back: p.Back, Store: t.TempDir(), Bases: bases}))
		assert.Equal(t, before, snapshotTree(t, cp))
		assert.FileExists(t, filepath.Join(cp, "mine.txt"))
	})

	t.Run("a branch moved while the record is saved fails the preparation", func(t *testing.T) {
		t.Parallel()
		repo, cp, target, source := resolveRepo(t)
		before := snapshotTree(t, cp)
		var planned PreparedCopy
		c := ResolveCopy{Repo: repo, Copy: cp, Branch: taskBranch, Target: target, Source: source, Store: t.TempDir(),
			Bases: t.TempDir(), Planned: func(p PreparedCopy) error {
				planned = p
				gittest.Run(t, repo, "update-ref", "refs/heads/"+taskBranch, target)
				return nil
			}}

		_, err := g.PrepareResolution(t.Context(), c)
		require.ErrorIs(t, err, ErrMoved, "a run never starts on a copy that did not take in the merge")
		require.ErrorIs(t, err, ErrCopyUnchanged)
		assert.Equal(t, before, snapshotTree(t, cp))
		require.ErrorIs(t, g.ResumeResolution(t.Context(), c, planned), ErrMoved)
	})

	t.Run("a prepared copy whose branch moved elsewhere keeps its record", func(t *testing.T) {
		t.Parallel()
		repo, cp, target, source := resolveRepo(t)
		c := ResolveCopy{Repo: repo, Copy: cp, Branch: taskBranch, Target: target, Source: source, Store: t.TempDir(),
			Bases: t.TempDir()}
		p, err := g.PrepareResolution(t.Context(), c)
		require.NoError(t, err)

		gittest.Run(t, repo, "update-ref", "refs/heads/"+taskBranch, target)
		err = g.ResumeResolution(t.Context(), c, p)
		require.ErrorIs(t, err, ErrMoved)
		assert.NotErrorIs(t, err, ErrCopyUnchanged, "the copy holds the merge, so its record must stay to restore it")
	})

	t.Run("a preparation cut short after its record is saved resumes from the base store", func(t *testing.T) {
		t.Parallel()
		repo, cp, target, source := resolveRepo(t)
		before := snapshotTree(t, cp)
		bases := t.TempDir()
		var planned PreparedCopy
		crash := errors.New("crash")

		_, err := g.PrepareResolution(t.Context(), ResolveCopy{Repo: repo, Copy: cp, Branch: taskBranch, Target: target,
			Source: source, Store: t.TempDir(), Bases: bases, Planned: func(p PreparedCopy) error {
				planned = p
				return crash
			}})
		require.ErrorIs(t, err, crash)
		assert.Equal(t, before, snapshotTree(t, cp), "the record is saved before the copy changes")

		c := ResolveCopy{Repo: repo, Copy: cp, Branch: taskBranch, Target: target, Source: source, Store: t.TempDir(),
			Bases: bases}
		require.NoError(t, g.ResumeResolution(t.Context(), c, planned))
		assert.Equal(t, source, gittest.Run(t, repo, "rev-parse", taskBranch))
		assert.Equal(t, planned.Base.Tree, snapshotTree(t, cp))
		assert.Equal(t, source, planned.Tip, "the recorded tip is the one before the preparation")
	})

	t.Run("git reads .gitattributes from the target, never from the source", func(t *testing.T) {
		t.Parallel()
		repo := mergeRepo(t)
		gittest.Write(t, repo, map[string]string{".gitattributes": "*.big filter=pointer\n", "a.txt": "base\n"})
		gittest.Commit(t, repo, "base")
		target := onBranch(t, repo, "release", "master", map[string]string{"a.txt": "target\n"})
		source := onBranch(t, repo, taskBranch, "master", map[string]string{"a.txt": "agent\n",
			".gitattributes": "*.big filter=pointer\n*.txt filter=mark merge=mark\n"})
		cp := filepath.Join(repo, ".desklet", "worktrees", "tsk_1")
		gittest.Run(t, repo, "worktree", "add", "-q", cp, taskBranch)
		marker := gittest.Filters(t, repo)
		ran := func() bool {
			_, err := os.Stat(marker)
			_ = os.Remove(marker)
			return err == nil
		}
		bases := t.TempDir()

		p, err := g.PrepareResolution(t.Context(), ResolveCopy{Repo: repo, Copy: cp, Branch: taskBranch, Target: target,
			Source: source, Store: t.TempDir(), Bases: bases})
		require.NoError(t, err)
		assert.False(t, ran(), "preparing the copy ran a filter the source's .gitattributes named")

		review, err := changes.StartGit(t.Context(), changes.Opts{Dir: cp, Private: t.TempDir(), TaskBase: &p.Base,
			Branch: taskBranch, Start: p.Tip, BaseStore: bases, Attributes: target})
		require.NoError(t, err)
		gittest.Write(t, cp, map[string]string{"a.txt": "resolved\n", "new.big": "data\n"})
		set, err := review.End(t.Context())
		require.NoError(t, err)
		sha, err := g.CommitResolution(t.Context(), ResolvedMerge{Repo: repo, Copy: cp, Base: p.Base, Reviewed: set.Tree,
			Target: target, Source: source, Store: t.TempDir(), Bases: bases})
		require.NoError(t, err)
		assert.False(t, ran(), "committing the resolution ran a filter the source's .gitattributes named")
		assert.Equal(t, "pointer:data", gittest.Run(t, repo, "cat-file", "blob", sha+":new.big"),
			"the target's own attributes still apply")

		require.NoError(t, g.RestoreCopy(t.Context(), RestoreCopy{Repo: repo, Copy: cp, Branch: taskBranch, Target: target,
			Marker: p.Base.Commit, Tip: p.Tip, Back: p.Back, Store: t.TempDir(), Bases: bases}))
		assert.False(t, ran(), "restoring the copy ran a filter the source's .gitattributes named")
	})

	t.Run("a binary conflict needs the person's side pick", func(t *testing.T) {
		t.Parallel()
		repo := mergeRepo(t)
		gittest.Write(t, repo, map[string]string{"img.bin": "base\x00\n"})
		gittest.Commit(t, repo, "base")
		target := onBranch(t, repo, "release", "master", map[string]string{"img.bin": "target\x00\n"})
		source := onBranch(t, repo, taskBranch, "master", map[string]string{"img.bin": "agent\x00\n"})
		cp := filepath.Join(repo, ".desklet", "worktrees", "tsk_1")
		gittest.Run(t, repo, "worktree", "add", "-q", cp, taskBranch)

		_, err := g.PrepareResolution(t.Context(), ResolveCopy{Repo: repo, Copy: cp, Branch: taskBranch, Target: target,
			Source: source, Store: t.TempDir(), Bases: t.TempDir()})
		var picks *NotTextError
		require.ErrorAs(t, err, &picks)
		assert.Equal(t, []string{"img.bin"}, picks.Paths)
		assert.Equal(t, source, gittest.Run(t, repo, "rev-parse", taskBranch), "the copy's branch stays")
	})

	t.Run("an option in place of a commit id is refused before git runs", func(t *testing.T) {
		t.Parallel()
		_, err := g.PrepareResolution(t.Context(), ResolveCopy{Repo: t.TempDir(), Copy: t.TempDir(), Branch: taskBranch,
			Target: strings.Repeat("a", 40), Source: "--output=/tmp/x", Store: t.TempDir(), Bases: t.TempDir()})
		require.ErrorIs(t, err, ErrBadCommit)
	})

	t.Run("a copy changed after the review is refused", func(t *testing.T) {
		t.Parallel()
		repo, cp, target, source := resolveRepo(t)
		bases := t.TempDir()
		p, err := g.PrepareResolution(t.Context(), ResolveCopy{Repo: repo, Copy: cp, Branch: taskBranch, Target: target,
			Source: source, Store: t.TempDir(), Bases: bases})
		require.NoError(t, err)
		gittest.Write(t, cp, map[string]string{"a.txt": "resolved\n"})
		reviewed := snapshotTree(t, cp)
		gittest.Write(t, cp, map[string]string{"a.txt": "edited later\n"})

		_, err = g.CommitResolution(t.Context(), ResolvedMerge{Repo: repo, Copy: cp, Base: p.Base, Reviewed: reviewed,
			Target: target, Source: source, Store: t.TempDir(), Bases: bases})
		require.ErrorIs(t, err, ErrChanged)
	})
}
