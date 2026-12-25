package folders

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
)

func TestDetect(t *testing.T) {
	t.Parallel()
	repo := gittest.Repo(t, true)
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "sub"), 0o700))
	linked := filepath.Join(t.TempDir(), "linked")
	gittest.Run(t, repo, "worktree", "add", "-q", "-b", "other", linked)

	empty := gittest.Repo(t, false)
	plain := t.TempDir()

	tests := []struct {
		name string
		path string
		want Git
	}{
		{name: "plain folder", path: plain, want: Git{}},
		{name: "repo top level", path: repo, want: Git{Git: true, CanWorktree: true}},
		{name: "subdirectory", path: filepath.Join(repo, "sub"), want: Git{Git: true}},
		{name: "linked worktree", path: linked, want: Git{Git: true}},
		{name: "no commit", path: empty, want: Git{Git: true}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Detect(context.Background(), tc.path)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestRunGit_stalled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in git is a shell script")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nwhile /bin/sleep 0.1; do echo .; done &\nexec /bin/sleep 30\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700))
	t.Setenv("PATH", bin)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := runGit(ctx, nil, []string{"status"})
	require.Error(t, err)
	assert.Less(t, time.Since(start), 20*time.Second, "a child holding the output does not keep the call waiting")
}

func TestRunGit(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name  string
		check func(t *testing.T, repo string)
	}{
		{name: "an inherited GIT_DIR is ignored", check: func(t *testing.T, repo string) {
			other := gittest.Repo(t, true)
			gittest.Write(t, other, map[string]string{"other.txt": "x"})
			gittest.Run(t, other, "add", "other.txt")
			gittest.Run(t, other, "commit", "-q", "-m", "other")
			want := gittest.Run(t, repo, "rev-parse", "HEAD")
			t.Setenv("GIT_DIR", filepath.Join(other, ".git"))

			got, err := git(ctx, repo, "rev-parse", "HEAD")
			require.NoError(t, err)
			assert.Equal(t, want, got)
		}},
		{name: "repository hooks do not run", check: func(t *testing.T, repo string) {
			marker := filepath.Join(t.TempDir(), "ran")
			hook := "#!/bin/sh\necho x >> '" + filepath.ToSlash(marker) + "'\n"
			path := filepath.Join(repo, ".git", "hooks", "reference-transaction")
			require.NoError(t, os.WriteFile(path, []byte(hook), 0o700))

			var w Worktrees
			cp, err := w.Worktree(ctx, repo, "tsk_h1", "Task", "")
			require.NoError(t, err)
			removed, err := w.Remove(ctx, repo, cp, func() bool { return false })
			require.NoError(t, err)
			require.True(t, removed)
			assert.NoFileExists(t, marker)
		}},
		{name: "a replace ref does not change the base", check: func(t *testing.T, repo string) {
			tree := gittest.Run(t, repo, "rev-parse", "HEAD^{tree}")
			gittest.Write(t, repo, map[string]string{"planted.txt": "x"})
			gittest.Run(t, repo, "add", "planted.txt")
			planted := gittest.Run(t, repo, "commit-tree", gittest.Run(t, repo, "write-tree"), "-m", "planted")
			gittest.Run(t, repo, "replace", "HEAD", planted)

			base, err := headBase(ctx, repo)
			require.NoError(t, err)
			assert.Equal(t, tree, base.Tree)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.check(t, gittest.Repo(t, true))
		})
	}
}
