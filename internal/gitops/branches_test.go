package gitops

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
)

func TestGit_Branches(t *testing.T) {
	t.Parallel()
	t.Run("recent first, at most 200, head always listed", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		branchesByDate(t, repo, MaxBranches+5)
		gittest.Run(t, repo, "checkout", "-q", "b000")

		list, err := New(Opts{}).Branches(t.Context(), repo)
		require.NoError(t, err)

		require.Len(t, list.Names, MaxBranches-1)
		assert.Equal(t, []string{"master", "b204", "b203"}, list.Names[:3])
		assert.NotContains(t, list.Names[:MaxBranches-2], "b000")
		assert.Equal(t, "b000", list.Names[MaxBranches-2])
		assert.Equal(t, "b000", list.Head)

		assert.Len(t, list.Tips, MaxBranches-1)
		assert.Equal(t, gittest.Run(t, repo, "rev-parse", "b000"), list.Tips["b000"])
	})

	t.Run("odd names never reach the list", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		sha := gittest.Run(t, repo, "rev-parse", "HEAD")
		gittest.Run(t, repo, "branch", "desklet/task-abc123")
		gittest.Run(t, repo, "branch", "ok")
		gittest.Run(t, repo, "update-ref", "refs/heads/-x", sha)
		long := strings.Repeat("a/", 130) + "x"
		packed := fmt.Sprintf("%s refs/heads/%s\n%s refs/heads/bad\xffname\n", sha, long, sha)
		require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "packed-refs"), []byte(packed), 0o600))

		list, err := New(Opts{}).Branches(t.Context(), repo)
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"master", "ok"}, list.Names)
	})

	t.Run("detached, unborn and task-branch heads are empty", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		g := New(Opts{})

		gittest.Run(t, repo, "checkout", "-q", "--detach")
		list, err := g.Branches(t.Context(), repo)
		require.NoError(t, err)
		assert.Empty(t, list.Head)

		gittest.Run(t, repo, "checkout", "-q", "-b", "desklet/task-abc123")
		list, err = g.Branches(t.Context(), repo)
		require.NoError(t, err)
		assert.Empty(t, list.Head)
		assert.Equal(t, []string{"master"}, list.Names)

		gittest.Run(t, repo, "checkout", "-q", "--orphan", "fresh")
		list, err = g.Branches(t.Context(), repo)
		require.NoError(t, err)
		assert.Empty(t, list.Head)
	})

	t.Run("default is the remote's HEAD when it is a local branch", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		gittest.Run(t, repo, "branch", "main")
		gittest.Run(t, repo, "remote", "add", "origin", "git@github.com:acme/app.git")
		gittest.Run(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
		gittest.Run(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
		g := New(Opts{})

		list, err := g.Branches(t.Context(), repo)
		require.NoError(t, err)
		assert.Equal(t, "main", list.Default)

		gittest.Run(t, repo, "branch", "-D", "main")
		list, err = g.Branches(t.Context(), repo)
		require.NoError(t, err)
		assert.Empty(t, list.Default)
	})
}

func TestGit_Remote(t *testing.T) {
	t.Parallel()
	repo := gittest.Repo(t, true)
	gittest.Run(t, repo, "branch", "fork")
	g := New(Opts{})

	r, err := g.Remote(t.Context(), repo, "master")
	require.NoError(t, err)
	assert.Equal(t, Remote{}, r)

	gittest.Run(t, repo, "remote", "add", "origin", "https://gitlab.com/acme/app.git")
	gittest.Run(t, repo, "remote", "add", "gh", "ssh://git@github.com/acme/app.git")
	gittest.Run(t, repo, "config", "branch.fork.remote", "gh")

	r, err = g.Remote(t.Context(), repo, "master")
	require.NoError(t, err)
	assert.Equal(t, Remote{Name: "origin", URL: "https://gitlab.com/acme/app.git"}, r)

	r, err = g.Remote(t.Context(), repo, "fork")
	require.NoError(t, err)
	assert.Equal(t, Remote{Name: "gh", URL: "ssh://git@github.com/acme/app.git"}, r)
}

func TestGit_CheckedOut(t *testing.T) {
	t.Parallel()
	repo := gittest.Repo(t, true)
	gittest.Run(t, repo, "branch", "linked")
	gittest.Run(t, repo, "branch", "free")
	copyDir := filepath.Join(repo, ".desklet", "worktrees", "tsk_1")
	gittest.Run(t, repo, "worktree", "add", "-q", "-b", "desklet/task-tsk_1", copyDir)
	linked, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	linked = filepath.Join(linked, "wt")
	gittest.Run(t, repo, "worktree", "add", "-q", linked, "linked")
	g := New(Opts{})

	for branch, want := range map[string]string{
		"master":             repo,
		"desklet/task-tsk_1": copyDir,
		"linked":             linked,
		"free":               "",
	} {
		got, err := g.CheckedOut(t.Context(), repo, branch)
		require.NoError(t, err)
		assert.Equal(t, want, got, branch)
	}

	t.Run("a HEAD naming another case is on the branch's file where names fold", func(t *testing.T) {
		t.Parallel()
		if !caseInsensitive(t) {
			t.Skip("the temp folder tells names apart by case")
		}
		repo := gittest.Repo(t, true)
		gittest.Run(t, repo, "symbolic-ref", "HEAD", "refs/heads/Master")

		path, main, err := g.checkedOut(t.Context(), repo, "master")
		require.NoError(t, err)
		assert.Equal(t, repo, path)
		assert.True(t, main, "the main folder's files move with the branch")
	})

	t.Run("a branch named in another case is another branch where names differ", func(t *testing.T) {
		t.Parallel()
		if caseInsensitive(t) {
			t.Skip("the temp folder folds names that differ in case")
		}
		repo := gittest.Repo(t, true)
		gittest.Run(t, repo, "checkout", "-q", "-b", "Master")

		got, err := g.CheckedOut(t.Context(), repo, "master")
		require.NoError(t, err)
		assert.Empty(t, got)
		got, err = g.CheckedOut(t.Context(), repo, "Master")
		require.NoError(t, err)
		assert.Equal(t, repo, got)
	})
}

func caseInsensitive(t *testing.T) bool {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "probe"), nil, 0o600))
	_, err := os.Stat(filepath.Join(dir, "PROBE"))
	return err == nil
}

func branchesByDate(t *testing.T, repo string, n int) {
	t.Helper()

	var stream strings.Builder
	for i := range n {
		fmt.Fprintf(&stream, "commit refs/heads/b%03d\ncommitter T <t@example.com> %d +0000\ndata 1\n%d\nfrom refs/heads/master\n\n",
			i, 1_700_000_000+i, i%10)
	}

	cmd := exec.Command("git", "-C", repo, "fast-import", "--quiet")
	cmd.Stdin = strings.NewReader(stream.String())
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}
