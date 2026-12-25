package gitops

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/folders/gittest"
)

const taskBranch = "desklet/task-abc123"

type commitCase struct {
	repo string
	c    TaskCommit
}

func newCommitCase(t *testing.T, dirty map[string]string) *commitCase {
	t.Helper()

	repo := gittest.Repo(t, true)
	gittest.Run(t, repo, "config", "user.name", "Person")
	gittest.Run(t, repo, "config", "user.email", "person@example.com")
	gittest.Write(t, repo, map[string]string{"a.txt": "one\n"})
	head := gittest.Commit(t, repo, "files")
	gittest.Write(t, repo, dirty)

	store := t.TempDir()
	base, start, err := changes.Snapshot(t.Context(), changes.Opts{Dir: repo, BaseStore: store})
	require.NoError(t, err)
	cp, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	cp = filepath.Join(cp, "copy")
	gittest.Run(t, repo, "worktree", "add", "-q", "-b", taskBranch, cp, start)
	gittest.Write(t, cp, dirty)

	return &commitCase{repo: repo, c: TaskCommit{Repo: repo, Copy: cp, Branch: taskBranch, Base: base,
		Snapshot: base.Commit != head, Start: start, BaseStore: store, Message: "Add the notes", Store: t.TempDir()}}
}

// newLegacyCommitCase is an older host's copy: its snapshot commit is in the repository and the branch starts at it
func newLegacyCommitCase(t *testing.T, dirty map[string]string) *commitCase {
	t.Helper()

	repo := gittest.Repo(t, true)
	gittest.Run(t, repo, "config", "user.name", "Person")
	gittest.Run(t, repo, "config", "user.email", "person@example.com")
	gittest.Write(t, repo, map[string]string{"a.txt": "one\n"})
	gittest.Commit(t, repo, "files")
	gittest.Write(t, repo, dirty)

	snap := gittest.Commit(t, repo, "snapshot")
	tree := gittest.Run(t, repo, "rev-parse", snap+"^{tree}")
	gittest.Run(t, repo, "reset", "-q", "HEAD^")

	cp, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	cp = filepath.Join(cp, "copy")
	gittest.Run(t, repo, "worktree", "add", "-q", "-b", taskBranch, cp, snap)

	return &commitCase{repo: repo, c: TaskCommit{Repo: repo, Copy: cp, Branch: taskBranch,
		Base: changes.Commit{Commit: snap, Tree: tree}, Snapshot: true, Message: "Add the notes", Store: t.TempDir()}}
}

func (k *commitCase) agent(t *testing.T, files map[string]string) {
	t.Helper()
	gittest.Write(t, k.c.Copy, files)

	p, err := changes.OpenPrivate(t.Context(), k.c.Copy, t.TempDir(), k.c.Base.Tree, k.c.BaseStore)
	require.NoError(t, err)
	k.c.Reviewed, err = p.Snapshot(t.Context())
	require.NoError(t, err)
}

func (k *commitCase) show(t *testing.T, rev string) string {
	t.Helper()
	return gittest.Run(t, k.repo, "show", "-s", "--format=%P|%an <%ae>|%B", rev)
}

func TestGit_Commit(t *testing.T) {
	t.Parallel()
	g := New(Opts{})

	t.Run("a clean base commits the reviewed tree on it and a repeat answers the recorded commit", func(t *testing.T) {
		t.Parallel()
		k := newCommitCase(t, nil)
		k.agent(t, map[string]string{"b.txt": "agent\n"})
		before := gittest.Run(t, k.repo, "rev-parse", taskBranch)
		k.c.Record = func(string) error { return errors.New("disk full") }
		_, err := g.Commit(t.Context(), k.c)
		require.Error(t, err)
		assert.Equal(t, before, gittest.Run(t, k.repo, "rev-parse", taskBranch), "an unrecorded commit never moves the branch")

		k.c.Record = func(sha string) error { k.c.Made = sha; return nil }
		sha, err := g.Commit(t.Context(), k.c)
		require.NoError(t, err)
		assert.Equal(t, sha, k.c.Made)
		assert.Equal(t, k.c.Start+"|Person <person@example.com>|Add the notes", k.show(t, sha))
		assert.Equal(t, k.c.Reviewed, gittest.Run(t, k.repo, "rev-parse", sha+"^{tree}"))
		assert.Equal(t, sha, gittest.Run(t, k.repo, "rev-parse", taskBranch))
		assert.Empty(t, gittest.Run(t, k.c.Copy, "status", "--porcelain"))

		k.c.Record = nil
		again, err := g.Commit(t.Context(), k.c)
		require.NoError(t, err)
		assert.Equal(t, sha, again)
	})

	t.Run("an agent's own commit of the reviewed tree is never taken as the task commit", func(t *testing.T) {
		t.Parallel()
		k := newCommitCase(t, nil)
		k.agent(t, map[string]string{"b.txt": "agent\n"})
		gittest.Run(t, k.c.Copy, "add", "-A")
		gittest.Run(t, k.c.Copy, "-c", "user.name=Agent", "-c", "user.email=agent@example.com", "commit", "-q",
			"-m", k.c.Message)
		agent := gittest.Run(t, k.repo, "rev-parse", taskBranch)

		sha, err := g.Commit(t.Context(), k.c)
		require.NoError(t, err)
		assert.NotEqual(t, agent, sha)
		assert.Equal(t, k.c.Start+"|Person <person@example.com>|Add the notes", k.show(t, sha))
	})

	for name, newCase := range map[string]func(*testing.T, map[string]string) *commitCase{
		"": newCommitCase, ", an older host's snapshot in the repository": newLegacyCommitCase} {
		t.Run("a dirty base keeps the person's uncommitted files out of the commit"+name, func(t *testing.T) {
			t.Parallel()
			k := newCase(t, map[string]string{"a.txt": "mine\n", "u.txt": "untracked\n"})
			require.True(t, k.c.Snapshot)
			head := gittest.Run(t, k.repo, "rev-parse", "HEAD")
			k.agent(t, map[string]string{"b.txt": "agent\n"})

			sha, err := g.Commit(t.Context(), k.c)
			require.NoError(t, err)
			assert.Equal(t, head+"|Person <person@example.com>|Add the notes", k.show(t, sha))
			assert.Equal(t, "README.md\na.txt\nb.txt", gittest.Run(t, k.repo, "ls-tree", "--name-only", sha))
			assert.Equal(t, "one", gittest.Run(t, k.repo, "show", sha+":a.txt"))
			assert.Equal(t, "mine\n", readFile(t, k.repo, "a.txt"))
		})
	}

	t.Run("an overlap with uncommitted edits refuses until the person commits them", func(t *testing.T) {
		t.Parallel()
		k := newCommitCase(t, map[string]string{"a.txt": "mine\n"})
		k.agent(t, map[string]string{"a.txt": "agent\n"})
		before := gittest.Run(t, k.repo, "rev-parse", taskBranch)

		_, err := g.Commit(t.Context(), k.c)
		var overlap *OverlapError
		require.ErrorAs(t, err, &overlap)
		assert.Equal(t, []string{"a.txt"}, overlap.Paths)
		assert.Equal(t, before, gittest.Run(t, k.repo, "rev-parse", taskBranch))

		committed := gittest.Commit(t, k.repo, "my edit")
		sha, err := g.Commit(t.Context(), k.c)
		require.NoError(t, err)
		assert.Equal(t, committed+"|Person <person@example.com>|Add the notes", k.show(t, sha))
		assert.Equal(t, "agent", gittest.Run(t, k.repo, "show", sha+":a.txt"))
	})

	t.Run("an overlap after the person committed names the paths that overlap the new HEAD", func(t *testing.T) {
		t.Parallel()
		k := newCommitCase(t, map[string]string{"a.txt": "mine\n"})
		k.agent(t, map[string]string{"a.txt": "agent\n", "c.txt": "agent\n"})
		gittest.Write(t, k.repo, map[string]string{"c.txt": "mine\n"})
		gittest.Commit(t, k.repo, "my edits")

		_, err := g.Commit(t.Context(), k.c)
		var overlap *OverlapError
		require.ErrorAs(t, err, &overlap)
		assert.Equal(t, []string{"c.txt"}, overlap.Paths)
	})

	t.Run("a forbidden path refuses with its name", func(t *testing.T) {
		t.Parallel()
		k := newCommitCase(t, nil)
		k.agent(t, map[string]string{".Desklet/review.toml": "x\n"})

		_, err := g.Commit(t.Context(), k.c)
		var forbidden *ForbiddenError
		require.ErrorAs(t, err, &forbidden)
		assert.Equal(t, ".Desklet/review.toml", forbidden.Path)
	})

	t.Run("an object that no longer matches its id", func(t *testing.T) {
		t.Parallel()
		k := newCommitCase(t, nil)
		k.agent(t, map[string]string{"a.txt": "changed\n"})
		blob := gittest.Run(t, k.repo, "rev-parse", "HEAD:a.txt")
		other := gittest.Run(t, k.repo, "rev-parse", "HEAD:README.md")
		object := func(id string) string { return filepath.Join(k.repo, ".git", "objects", id[:2], id[2:]) }
		data, err := os.ReadFile(object(other))
		require.NoError(t, err)
		require.NoError(t, os.Chmod(object(blob), 0o600))
		require.NoError(t, os.WriteFile(object(blob), data, 0o600))

		_, err = g.Commit(t.Context(), k.c)
		require.ErrorIs(t, err, ErrTampered)
	})

	t.Run("the copy changed after the review", func(t *testing.T) {
		t.Parallel()
		k := newCommitCase(t, nil)
		k.agent(t, map[string]string{"b.txt": "agent\n"})
		gittest.Write(t, k.c.Copy, map[string]string{"b.txt": "later\n"})

		_, err := g.Commit(t.Context(), k.c)
		require.ErrorIs(t, err, ErrChanged)
	})

	t.Run("no identity in the folder", func(t *testing.T) {
		t.Parallel()
		k := newCommitCase(t, nil)
		k.agent(t, map[string]string{"b.txt": "agent\n"})
		gittest.Run(t, k.repo, "config", "--unset", "user.email")

		_, err := g.Commit(t.Context(), k.c)
		require.ErrorIs(t, err, ErrNoIdentity)
	})

	t.Run("signing on passes the folder's key to its signer", func(t *testing.T) {
		t.Parallel()
		k := newCommitCase(t, nil)
		k.agent(t, map[string]string{"b.txt": "agent\n"})
		args := filepath.Join(t.TempDir(), "args")
		signer := filepath.Join(t.TempDir(), "signer")
		script := "#!/bin/sh\necho \"$@\" > '" + filepath.ToSlash(args) + "'\ncat > /dev/null\n" +
			"printf '\\n[GNUPG:] SIG_CREATED \\n' >&2\n" +
			"printf -- '-----BEGIN PGP SIGNATURE-----\\n\\nfake\\n-----END PGP SIGNATURE-----\\n'\n"
		require.NoError(t, os.WriteFile(signer, []byte(script), 0o700))
		gittest.Run(t, k.repo, "config", "commit.gpgSign", "true")
		gittest.Run(t, k.repo, "config", "user.signingKey", "KEY123")
		gittest.Run(t, k.repo, "config", "gpg.program", signer)

		sha, err := g.Commit(t.Context(), k.c)
		require.NoError(t, err)
		assert.Contains(t, gittest.Run(t, k.repo, "cat-file", "commit", sha), "gpgsig -----BEGIN PGP SIGNATURE-----")
		assert.Contains(t, readFile(t, filepath.Dir(args), "args"), "KEY123")
	})
}

func TestGit_Commit_hooksNeverRun(t *testing.T) {
	t.Parallel()
	k := newCommitCase(t, map[string]string{"a.txt": "mine\n"})
	k.agent(t, map[string]string{"b.txt": "agent\n"})
	marker := markerHooks(t, k.repo)

	_, err := New(Opts{}).Commit(t.Context(), k.c)
	require.NoError(t, err)

	_, err = os.Stat(marker)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestGit_resetCopy(t *testing.T) {
	t.Parallel()
	k := newCommitCase(t, nil)
	g := New(Opts{})

	gittest.Run(t, k.c.Copy, "checkout", "-q", "--detach")
	require.NoError(t, g.resetCopy(t.Context(), k.c, k.c.Start), "a detached copy is left as it is")

	head := filepath.Join(k.repo, ".git", "worktrees", "copy", "HEAD")
	require.NoError(t, os.WriteFile(head, []byte("garbage\n"), 0o600))
	require.Error(t, g.resetCopy(t.Context(), k.c, k.c.Start), "an unreadable HEAD is an error, not a detached copy")
}

func readFile(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	require.NoError(t, err)
	return string(data)
}
