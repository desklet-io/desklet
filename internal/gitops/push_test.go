package gitops

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
)

func pushRepo(t *testing.T) (repo, remote string) {
	t.Helper()

	repo = mergeRepo(t)
	remote = filepath.Join(t.TempDir(), "remote.git")
	require.NoError(t, os.MkdirAll(remote, 0o750))
	gittest.Run(t, remote, "init", "-q", "--bare")
	gittest.Run(t, repo, "remote", "add", "origin", remote)
	return repo, remote
}

func remoteHead(t *testing.T, remote, branch string) string {
	t.Helper()
	out, _ := New(Opts{}).run(t.Context(), "", "--git-dir="+remote, "rev-parse", "-q", "--verify", headsPrefix+branch)
	return out
}

func TestGit_Push(t *testing.T) {
	t.Parallel()
	g := New(Opts{})

	t.Run("a first push creates the remote branch and sets the upstream, a second one updates it", func(t *testing.T) {
		t.Parallel()
		repo, remote := pushRepo(t)
		sha := onBranch(t, repo, "feature", "master", map[string]string{"a.txt": "one\n"})

		res, err := g.Push(t.Context(), PushSpec{Repo: repo, Branch: "feature", Sha: sha})
		require.NoError(t, err)
		assert.Equal(t, PushResult{Destination: Destination{Remote: "origin", Branch: "feature"}}, res)
		assert.Equal(t, sha, remoteHead(t, remote, "feature"))
		assert.Equal(t, "origin", gittestConfig(t, repo, "branch.feature.remote"))
		assert.Equal(t, "refs/heads/feature", gittestConfig(t, repo, "branch.feature.merge"))

		next := onBranch(t, repo, "feature", "", map[string]string{"a.txt": "two\n"})
		res, err = g.Push(t.Context(), PushSpec{Repo: repo, Branch: "feature", Sha: next})
		require.NoError(t, err)
		assert.True(t, res.Upstream)
		assert.Equal(t, next, remoteHead(t, remote, "feature"))

		res, err = g.Push(t.Context(), PushSpec{Repo: repo, Branch: "feature", Sha: next})
		require.NoError(t, err)
		assert.True(t, res.Already)
	})

	t.Run("an upstream with another name pushes to its merge ref", func(t *testing.T) {
		t.Parallel()
		repo, remote := pushRepo(t)
		gittest.Run(t, repo, "config", "branch.master.remote", "origin")
		gittest.Run(t, repo, "config", "branch.master.merge", "refs/heads/main")
		sha := gittest.Run(t, repo, "rev-parse", "master")

		res, err := g.Push(t.Context(), PushSpec{Repo: repo, Branch: "master", Sha: sha})
		require.NoError(t, err)
		assert.Equal(t, Destination{Remote: "origin", Branch: "main", Upstream: true}, res.Destination)
		assert.Equal(t, sha, remoteHead(t, remote, "main"))
		assert.Empty(t, remoteHead(t, remote, "master"))
	})

	t.Run("a remote with newer commits rejects the push and keeps them", func(t *testing.T) {
		t.Parallel()
		repo, remote := pushRepo(t)
		gittest.Run(t, repo, "push", "-q", "-u", "origin", "master")
		theirs := onBranch(t, repo, "theirs", "master", map[string]string{"t.txt": "remote\n"})
		gittest.Run(t, repo, "push", "-q", "origin", theirs+":refs/heads/master")
		mine := onBranch(t, repo, "master", "", map[string]string{"m.txt": "mine\n"})

		_, err := g.Push(t.Context(), PushSpec{Repo: repo, Branch: "master", Sha: mine})
		require.ErrorIs(t, err, ErrRejected)
		assert.Equal(t, theirs, remoteHead(t, remote, "master"))
	})

	t.Run("a branch without an upstream never moves someone else's remote branch", func(t *testing.T) {
		t.Parallel()
		repo, remote := pushRepo(t)
		theirs := onBranch(t, repo, "other", "master", map[string]string{"o.txt": "someone\n"})
		gittest.Run(t, repo, "push", "-q", "origin", theirs+":refs/heads/feature")
		mine := onBranch(t, repo, "feature", "master", map[string]string{"f.txt": "mine\n"})

		_, err := g.Push(t.Context(), PushSpec{Repo: repo, Branch: "feature", Sha: mine})
		require.ErrorIs(t, err, ErrRemoteExists)
		assert.Equal(t, theirs, remoteHead(t, remote, "feature"))
		assert.Empty(t, gittestConfig(t, repo, "branch.feature.remote"))
	})

	t.Run("refusals", func(t *testing.T) {
		t.Parallel()
		repo := mergeRepo(t)
		sha := gittest.Run(t, repo, "rev-parse", "master")
		_, err := g.Push(t.Context(), PushSpec{Repo: repo, Branch: "master", Sha: sha})
		require.ErrorIs(t, err, ErrNoRemote)

		_, err = g.Push(t.Context(), PushSpec{Repo: repo, Branch: taskBranch, Sha: sha})
		require.ErrorIs(t, err, ErrBadBranch)

		gittest.Run(t, repo, "remote", "add", "origin", filepath.Join(t.TempDir(), "missing.git"))
		_, err = g.Push(t.Context(), PushSpec{Repo: repo, Branch: "master", Sha: sha})
		require.ErrorIs(t, err, ErrUnreachable)
		assert.NotContains(t, err.Error(), "missing.git")
	})
}

func TestGit_Push_lfsWithoutGitLFS(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Git for Windows ships git-lfs inside its install, so no PATH hides it from git")
	}
	repo, remote := pushRepo(t)
	sha := onBranch(t, repo, "feature", "master", map[string]string{".gitattributes": "*.bin filter=lfs diff=lfs\n"})
	marker := filepath.Join(t.TempDir(), "alias-ran")
	gittest.Run(t, repo, "config", "alias.lfs", "!echo ran > '"+marker+"'")

	git, err := exec.LookPath("git")
	require.NoError(t, err)
	bin := t.TempDir()
	require.NoError(t, os.Symlink(git, filepath.Join(bin, "git")))
	t.Setenv("PATH", bin)

	_, err = New(Opts{}).Push(t.Context(), PushSpec{Repo: repo, Branch: "feature", Sha: sha})
	require.ErrorIs(t, err, ErrNoLFS)
	assert.Empty(t, remoteHead(t, remote, "feature"))
	assert.NoFileExists(t, marker, "an lfs alias in the folder's config never stands in for git-lfs")
}

func TestGit_Push_lfsConfigOfTheFolder(t *testing.T) {
	repo, remote := pushRepo(t)
	sha := onBranch(t, repo, "feature", "master", map[string]string{
		".gitattributes": "*.bin filter=lfs diff=lfs\n",
		".lfsconfig":     "[lfs]\n\turl = https://lfs.example/own\n",
	})
	gittest.Run(t, repo, "checkout", "-q", "feature")
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".lfsconfig"), []byte("[lfs]\n\turl = https://other.example/x\n"), 0o600))

	_, err := New(Opts{}).Push(t.Context(), PushSpec{Repo: repo, Branch: "feature", Sha: sha})
	require.ErrorIs(t, err, ErrLFSConfig)
	assert.Empty(t, remoteHead(t, remote, "feature"), "nothing leaves while the folder names another LFS server")
}

func TestPushError(t *testing.T) {
	dst := Destination{Remote: "origin", Branch: "main"}
	tests := []struct {
		name      string
		stderr    string
		porcelain string
		want      error
	}{
		{name: "ssh key refused", stderr: "git@github.com: Permission denied (publickey).", want: ErrSignIn},
		{name: "https sign-in", stderr: "fatal: Authentication failed for 'https://github.com/a/b.git/'", want: ErrSignIn},
		{name: "no prompt allowed", stderr: "fatal: could not read Username for 'https://github.com'", want: ErrSignIn},
		{name: "https 403", stderr: "remote: Permission to a/b.git denied to bot.\nfatal: unable to access " +
			"'https://github.com/a/b.git/': The requested URL returned error: 403", want: ErrSignIn},
		{name: "dns", stderr: "fatal: unable to access 'https://x/': Could not resolve host: x", want: ErrUnreachable},
		{name: "a missing remote whose path has 403 in it", stderr: "fatal: '/tmp/TestGit_Push4031/001/missing.git' does " +
			"not appear to be a git repository\nfatal: Could not read from remote repository.", want: ErrUnreachable},
		{name: "non-fast-forward", porcelain: "!\tabc:refs/heads/main\t[rejected] (non-fast-forward)", want: ErrRejected},
		{name: "lease", porcelain: "!\tabc:refs/heads/main\t[rejected] (stale info)", want: ErrRemoteExists},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := pushError(&exitError{cmd: "push", code: 128, err: errors.New("exit status 128"), stderr: tt.stderr},
				tt.porcelain, dst)
			require.ErrorIs(t, err, tt.want)
		})
	}

	err := pushError(&exitError{cmd: "push", code: 1, err: errors.New("exit status 1"), stderr: "secret banner"}, "", dst)
	assert.NotContains(t, err.Error(), "secret banner")
}

func TestGit_Push_hooksNeverRun(t *testing.T) {
	t.Parallel()
	repo, remote := pushRepo(t)
	sha := onBranch(t, repo, "feature", "master", map[string]string{"a.txt": "one\n"})
	marker := markerHooks(t, repo)

	_, err := New(Opts{}).Push(t.Context(), PushSpec{Repo: repo, Branch: "feature", Sha: sha})
	require.NoError(t, err)
	assert.Equal(t, sha, remoteHead(t, remote, "feature"))

	_, err = os.Stat(marker)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestGit_FetchBranch_followUp(t *testing.T) {
	t.Parallel()
	g := New(Opts{})
	repo, remote := pushRepo(t)
	opened := onBranch(t, repo, "feature", "master", map[string]string{"a.txt": "one\n"})
	_, err := g.Push(t.Context(), PushSpec{Repo: repo, Branch: "feature", Sha: opened})
	require.NoError(t, err)

	theirs := onBranch(t, repo, "theirs", "feature", map[string]string{"b.txt": "a reviewer's commit\n"})
	gittest.Run(t, repo, "push", "-q", remote, "theirs:feature")
	gittest.Run(t, repo, "branch", "-q", "-D", "theirs")

	tracking := gittest.Run(t, repo, "for-each-ref", "--format=%(objectname)", "refs/remotes/origin/feature")

	dst, err := g.PushDestination(t.Context(), repo, "feature")
	require.NoError(t, err)
	head, err := g.FetchBranch(t.Context(), repo, dst)
	require.NoError(t, err)
	assert.Equal(t, theirs, head, "the copy starts at the pull request's head, not the local branch")
	assert.Equal(t, opened, gittest.Run(t, repo, "rev-parse", "feature"), "the fetch moves no branch of the person")
	assert.Equal(t, tracking, gittest.Run(t, repo, "for-each-ref", "--format=%(objectname)", "refs/remotes/origin/feature"),
		"the fetch moves no remote-tracking ref")

	task := onBranch(t, repo, "desklet/fix-a1b2c3", head, map[string]string{"a.txt": "fixed\n"})

	_, err = g.Merge(t.Context(), MergeSpec{Repo: repo, Target: "feature", Source: task, Task: true})
	var extra *ExtraCommitsError
	require.ErrorAs(t, err, &extra, "without the pull request head the reviewer's commit counts as extra")

	m, err := g.Merge(t.Context(), MergeSpec{Repo: repo, Target: "feature", Source: task, Task: true, Upstream: head})
	require.NoError(t, err)
	assert.True(t, m.FastForward)
	assert.Equal(t, task, m.New)

	_, err = g.Push(t.Context(), PushSpec{Repo: repo, Branch: "feature", Sha: m.New})
	require.NoError(t, err, "a descendant of the remote head pushes without force")
	assert.Equal(t, task, remoteHead(t, remote, "feature"))
	assert.Equal(t, theirs, gittest.Run(t, repo, "rev-parse", task+"^"), "the reviewer's commit stays under the fix")
}
