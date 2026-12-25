package gitops

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
)

func TestGit_ValidBranch(t *testing.T) {
	repo := gittest.Repo(t, true)
	gittest.Run(t, repo, "checkout", "-q", "-b", "dev")
	gittest.Run(t, repo, "checkout", "-q", "master")
	t.Chdir(repo)
	g := New(Opts{})

	tests := []struct {
		name string
		ok   bool
	}{
		{"main", true},
		{"feature/ünïcode", true},
		{"", false},
		{"HEAD", false},
		{"@{-1}", false},
		{"@", false},
		{"-x", false},
		{"refs/heads/main", false},
		{"desklet/task-abc123", false},
		{"Desklet/task-abc123", false},
		{"desklets/notes", true},
		{"a..b", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := g.ValidBranch(t.Context(), tt.name)
			if tt.ok {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, ErrBadBranch)
		})
	}
}

func TestGit_Resolve(t *testing.T) {
	t.Parallel()
	repo := gittest.Repo(t, true)
	sha := gittest.Run(t, repo, "rev-parse", "HEAD")
	gittest.Run(t, repo, "branch", "feature/x")
	tree := gittest.Run(t, repo, "rev-parse", "HEAD^{tree}")
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "refs", "heads", "tree"), []byte(tree+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "packed-refs"), []byte(sha+" refs/heads/packed\n"), 0o600))
	g := New(Opts{})

	tests := []struct {
		branch string
		want   string
	}{
		{"master", sha},
		{"feature/x", sha},
		{"packed", sha},
		{"Master", ""},
		{"Feature/x", ""},
		{"feature/X", ""},
		{"Packed", ""},
		{"feature", ""},
		{"feature/*", ""},
		{"tree", ""},
		{"missing", ""},
	}
	for _, tt := range tests {
		t.Run(tt.branch, func(t *testing.T) {
			got, err := g.Resolve(t.Context(), repo, tt.branch)
			if tt.want == "" {
				require.ErrorIs(t, err, ErrNoBranch)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestGit_DeleteBranch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		prepare func(t *testing.T, repo string) (sha string)
		wantErr error
		gone    bool
	}{
		{"merged", func(t *testing.T, repo string) string {
			return gittest.Run(t, repo, "rev-parse", "feature/done")
		}, nil, true},
		{"moved", func(t *testing.T, repo string) string {
			sha := gittest.Run(t, repo, "rev-parse", "feature/done")
			gittest.Run(t, repo, "branch", "-f", "feature/done", "master")
			return sha
		}, ErrMoved, false},
		{"not merged", func(t *testing.T, repo string) string {
			gittest.Run(t, repo, "checkout", "-q", "feature/done")
			sha := gittest.Commit(t, repo, "later")
			gittest.Run(t, repo, "checkout", "-q", "master")
			return sha
		}, ErrNotMerged, false},
		{"checked out in a linked worktree", func(t *testing.T, repo string) string {
			gittest.Run(t, repo, "worktree", "add", "-q", filepath.Join(t.TempDir(), "wt"), "feature/done")
			return gittest.Run(t, repo, "rev-parse", "feature/done")
		}, ErrCheckedOut, false},
		{"already gone", func(t *testing.T, repo string) string {
			sha := gittest.Run(t, repo, "rev-parse", "feature/done")
			gittest.Run(t, repo, "update-ref", "-d", "refs/heads/feature/done")
			return sha
		}, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			repo := gittest.Repo(t, true)
			gittest.Run(t, repo, "branch", "feature/done")
			gittest.Run(t, repo, "config", "branch.feature/done.remote", "origin")
			gittest.Commit(t, repo, "on master")
			sha := tt.prepare(t, repo)
			g := New(Opts{})

			err := g.DeleteBranch(t.Context(), repo, "feature/done", sha, "master")
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}

			_, err = g.Resolve(t.Context(), repo, "feature/done")
			assert.Equal(t, tt.gone, err != nil)
			if tt.gone {
				_, err := os.Stat(filepath.Join(repo, ".git", "logs", "refs", "heads", "feature", "done"))
				assert.ErrorIs(t, err, os.ErrNotExist)
				assert.Empty(t, gittestConfig(t, repo, "branch.feature/done.remote"))
			}
		})
	}

	t.Run("a task branch", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		gittest.Run(t, repo, "branch", "desklet/task-abc123")
		sha := gittest.Run(t, repo, "rev-parse", "HEAD")

		err := New(Opts{}).DeleteBranch(t.Context(), repo, "desklet/task-abc123", sha, "master")
		require.ErrorIs(t, err, ErrBadBranch)
	})

	cases := []struct {
		name, branch, target string
		wantErr              error
	}{
		{"a branch named in another case is not there", "Feature/Done", "master", nil},
		{"a target named in another case is not there", "feature/done", "Master", ErrNotMerged},
		{"the branch is its own target", "feature/done", "feature/done", ErrNotMerged},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			repo := gittest.Repo(t, true)
			gittest.Run(t, repo, "branch", "feature/done")
			gittest.Run(t, repo, "config", "branch.feature/done.remote", "origin")
			gittest.Commit(t, repo, "on master")
			sha := gittest.Run(t, repo, "rev-parse", "feature/done")

			err := New(Opts{}).DeleteBranch(t.Context(), repo, tt.branch, sha, tt.target)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, sha, gittest.Run(t, repo, "for-each-ref", "--format=%(objectname)", "refs/heads/feature/done"))
			assert.Equal(t, "origin", gittestConfig(t, repo, "branch.feature/done.remote"))
		})
	}
}

func TestGit_hooksNeverRun(t *testing.T) {
	t.Parallel()
	repo := gittest.Repo(t, true)
	marker := markerHooks(t, repo)

	g := New(Opts{})
	sha := gittest.Run(t, repo, "-c", "core.hooksPath=/dev/null", "rev-parse", "HEAD")
	_, err := g.Merge(t.Context(), MergeSpec{Repo: repo, Target: "feature/x", Source: sha, NewBranch: true})
	require.NoError(t, err)
	_, err = g.Branches(t.Context(), repo)
	require.NoError(t, err)
	require.NoError(t, g.DeleteBranch(t.Context(), repo, "feature/x", sha, "master"))

	_, err = os.Stat(marker)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func markerHooks(t *testing.T, repo string) string {
	t.Helper()

	marker := filepath.Join(t.TempDir(), "ran")
	hooks := filepath.Join(t.TempDir(), "hooks")
	require.NoError(t, os.MkdirAll(hooks, 0o750))
	for _, dir := range []string{hooks, filepath.Join(repo, ".git", "hooks")} {
		for _, name := range []string{"reference-transaction", "post-checkout", "pre-commit", "post-index-change",
			"post-merge", "pre-merge-commit", "pre-push"} {
			script := "#!/bin/sh\necho " + name + " >> " + marker + "\n"
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700))
		}
	}
	gittest.Run(t, repo, "config", "core.hooksPath", hooks)
	return marker
}

func gittestConfig(t *testing.T, repo, key string) string {
	t.Helper()
	out, _ := New(Opts{}).run(t.Context(), repo, "config", "--get", key)
	return out
}
