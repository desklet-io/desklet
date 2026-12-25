package gitops

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
)

func TestGit_MoveRef(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		branch  string
		prepare func(t *testing.T, repo string)
		touched []string
		wantErr error
		status  string
	}{
		{name: "a clean checkout follows the branch", branch: "master"},
		{name: "an edit of a file the merge does not touch stays", branch: "master",
			prepare: func(t *testing.T, repo string) { gittest.Write(t, repo, map[string]string{"c.txt": "mine\n"}) },
			status:  "M c.txt"},
		{name: "an edit of a touched file refuses", branch: "master",
			prepare: func(t *testing.T, repo string) { gittest.Write(t, repo, map[string]string{"a.txt": "mine\n"}) },
			touched: []string{"a.txt"}},
		{name: "a staged edit of a touched file refuses", branch: "master",
			prepare: func(t *testing.T, repo string) {
				gittest.Write(t, repo, map[string]string{"a.txt": "mine\n"})
				gittest.Run(t, repo, "add", "a.txt")
				gittest.Write(t, repo, map[string]string{"a.txt": "one\n"})
			},
			touched: []string{"a.txt"}},
		{name: "an ignored file where a new file goes refuses", branch: "master",
			prepare: func(t *testing.T, repo string) {
				gittest.Write(t, repo, map[string]string{".git/info/exclude": "b.txt\n", "b.txt": "ignored\n"})
			},
			touched: []string{"b.txt"}},
		{name: "an untracked file where a new file goes refuses", branch: "master",
			prepare: func(t *testing.T, repo string) { gittest.Write(t, repo, map[string]string{"b.txt": "mine\n"}) },
			touched: []string{"b.txt"}},
		{name: "a target open in a linked worktree refuses", branch: "feature",
			prepare: func(t *testing.T, repo string) {
				gittest.Run(t, repo, "worktree", "add", "-q", filepath.Join(t.TempDir(), "wt"), "feature")
			},
			wantErr: ErrOpenElsewhere},
		{name: "a target checked out nowhere moves alone", branch: "feature"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			repo := mergeRepo(t)
			gittest.Write(t, repo, map[string]string{"a.txt": "one\n", "c.txt": "c\n", "d.txt": "d\n"})
			old := gittest.Commit(t, repo, "files")
			gittest.Run(t, repo, "branch", "feature")
			src := onBranch(t, repo, taskBranch, "master", map[string]string{"a.txt": "agent\n", "b.txt": "new\n"}, "d.txt")
			if tt.prepare != nil {
				tt.prepare(t, repo)
			}
			before := gittest.Run(t, repo, "status", "--porcelain")

			err := New(Opts{}).MoveRef(t.Context(), Move{Repo: repo, Branch: tt.branch, New: src, Old: old,
				Store: t.TempDir()})

			if tt.touched != nil || tt.wantErr != nil {
				if tt.touched != nil {
					var touched *TouchedError
					require.ErrorAs(t, err, &touched)
					assert.Equal(t, tt.touched, touched.Paths)
				}
				if tt.wantErr != nil {
					require.ErrorIs(t, err, tt.wantErr)
				}
				assert.Equal(t, old, gittest.Run(t, repo, "rev-parse", tt.branch))
				assert.Equal(t, before, gittest.Run(t, repo, "status", "--porcelain"))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, src, gittest.Run(t, repo, "rev-parse", tt.branch))
			if tt.branch != "master" {
				assert.Equal(t, "one\n", readFile(t, repo, "a.txt"))
				return
			}
			assert.Equal(t, "agent\n", readFile(t, repo, "a.txt"))
			assert.Equal(t, "new\n", readFile(t, repo, "b.txt"))
			assert.NoFileExists(t, filepath.Join(repo, "d.txt"))
			assert.Equal(t, tt.status, gittest.Run(t, repo, "status", "--porcelain"))
		})
	}
}

func TestGit_MoveRef_moved(t *testing.T) {
	t.Parallel()
	repo := mergeRepo(t)
	old := gittest.Run(t, repo, "rev-parse", "master")
	src := onBranch(t, repo, taskBranch, "master", map[string]string{"b.txt": "agent\n"})
	gittest.Write(t, repo, map[string]string{"c.txt": "mine\n"})
	moved := gittest.Commit(t, repo, "moved on")
	g := New(Opts{})

	for _, branch := range []string{"master", "free"} {
		gittest.Run(t, repo, "branch", "-f", "free", moved)
		err := g.MoveRef(t.Context(), Move{Repo: repo, Branch: branch, New: src, Old: old, Store: t.TempDir()})
		require.ErrorIs(t, err, ErrMoved, branch)
		assert.Equal(t, moved, gittest.Run(t, repo, "rev-parse", branch))
	}
	_, err := os.Stat(filepath.Join(repo, "b.txt"))
	assert.ErrorIs(t, err, os.ErrNotExist)
}
