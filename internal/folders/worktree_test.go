package folders

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/folders/gittest"
)

func TestWorktrees_Worktree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("creates, then reuses", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		hook := filepath.Join(repo, ".git", "hooks", "post-checkout")
		marker := filepath.Join(t.TempDir(), "hook-ran")
		require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0o700))

		var w Worktrees
		got, err := w.Worktree(ctx, repo, "tsk_01ABCDEF", "Fix the hero on mobile", "")
		require.NoError(t, err)
		head := gittest.Run(t, repo, "rev-parse", "HEAD")
		assert.Equal(t, Copy{Path: filepath.Join(repo, ".desklet", "worktrees", "tsk_01ABCDEF"),
			Branch: "desklet/fix-the-hero-on-mobile-ABCDEF",
			Base: &Base{Commit: head, Tree: gittest.Run(t, repo, "rev-parse", "HEAD^{tree}"), Start: head,
				Branch: "master"}}, got)
		assert.FileExists(t, filepath.Join(got.Path, "README.md"))
		assert.NoFileExists(t, marker)
		assert.Empty(t, gittest.Run(t, repo, "status", "--porcelain"))

		gittest.Commit(t, repo, "moved on")
		again, err := w.Worktree(ctx, repo, "tsk_01ABCDEF", "Renamed later", "")
		require.NoError(t, err)
		assert.Equal(t, Copy{Path: got.Path, Branch: got.Branch}, again, "a reused copy has no new base")
	})

	t.Run("a deleted copy is pruned and made again", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		own := filepath.Join(t.TempDir(), "unplugged")
		gittest.Run(t, repo, "worktree", "add", "-q", "-b", "mine", own)
		require.NoError(t, os.RemoveAll(own))

		var w Worktrees
		got, err := w.Worktree(ctx, repo, "tsk_02", "Task", "")
		require.NoError(t, err)
		require.NoError(t, os.RemoveAll(got.Path))

		again, err := w.Worktree(ctx, repo, "tsk_02", "Task", "")
		require.NoError(t, err)
		assert.Equal(t, Copy{Path: got.Path, Branch: got.Branch}, again, "the existing branch keeps its own base")
		assert.FileExists(t, filepath.Join(again.Path, "README.md"))
		assert.Contains(t, gittest.Run(t, repo, "worktree", "list"), "unplugged",
			"the person's own copy on a missing drive stays registered")
	})

	t.Run("a branch checked out elsewhere", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		gittest.Run(t, repo, "worktree", "add", "-q", "-b", "desklet/task-tsk_03", filepath.Join(t.TempDir(), "x"))

		var w Worktrees
		_, err := w.Worktree(ctx, repo, "tsk_03", "!!!", "")
		require.EqualError(t, err, "the branch desklet/task-tsk_03 is checked out in another copy")
	})

	t.Run("a linked .desklet is refused and nothing is created outside", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		outside := filepath.Join(filepath.Dir(repo), "out")
		require.NoError(t, os.Mkdir(outside, 0o700))
		if err := os.Symlink("../out", filepath.Join(repo, ".desklet")); err != nil {
			t.Skip("symlinks are not available:", err)
		}

		var w Worktrees
		_, err := w.Worktree(ctx, repo, "tsk_04", "Task", "")
		require.ErrorContains(t, err, "is a link: replace it with a folder")
		assert.NoDirExists(t, filepath.Join(outside, "worktrees"))
	})

	t.Run("starts at HEAD with the uncommitted files written in, or at HEAD alone when they cannot be copied", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		gittest.Write(t, repo, map[string]string{"app.go": "v1\n", "old.txt": "o\n", ".gitignore": "*.log\n"})
		headCommit := gittest.Commit(t, repo, "files")
		head := Base{Commit: headCommit, Tree: gittest.Run(t, repo, "rev-parse", "HEAD^{tree}"), Start: headCommit,
			Branch: "master"}
		gittest.Write(t, repo, map[string]string{"app.go": "v2\n", "draft.txt": "d\n", "x.log": "l\n"})
		require.NoError(t, os.Remove(filepath.Join(repo, "old.txt")))
		status := gittest.Run(t, repo, "status", "--porcelain")
		objects := gittest.Objects(t, repo)
		refs := gittest.Run(t, repo, "for-each-ref")

		store := t.TempDir()
		w := Worktrees{Store: func(string) (string, error) { return store, nil },
			Snapshot: func(ctx context.Context, repo, store string) (*Base, error) {
				c, start, err := changes.Snapshot(ctx, changes.Opts{Dir: repo, BaseStore: store})
				return &Base{Commit: c.Commit, Tree: c.Tree, Start: start}, err
			}}
		got, err := w.Worktree(ctx, repo, "tsk_05", "Task", "")
		require.NoError(t, err)
		assert.True(t, got.Base.Snapshot)
		assert.Equal(t, headCommit, got.Base.Start)
		assert.NotEqual(t, headCommit, got.Base.Commit)
		assert.False(t, got.FromHead)

		assert.Equal(t, headCommit, gittest.Run(t, got.Path, "rev-parse", "HEAD"))
		assert.Equal(t, "v2\n", read(t, got.Path, "app.go"))
		assert.Equal(t, "d\n", read(t, got.Path, "draft.txt"))
		assert.NoFileExists(t, filepath.Join(got.Path, "old.txt"))
		assert.NoFileExists(t, filepath.Join(got.Path, "x.log"), "ignored files stay in the folder")
		assert.Equal(t, status, gittest.Run(t, got.Path, "status", "--porcelain"))

		assert.Equal(t, objects, gittest.Objects(t, repo), "no object enters the repository")
		assert.Equal(t, headCommit+" commit\trefs/heads/"+got.Branch+"\n"+refs,
			gittest.Run(t, repo, "for-each-ref"), "the only new ref is the task branch at HEAD")

		require.NoError(t, os.RemoveAll(got.Path))
		w.Recorded = func(string) (Base, bool) { return *got.Base, true }
		again, err := w.Worktree(ctx, repo, "tsk_05", "Task", "")
		require.NoError(t, err)
		assert.Equal(t, "d\n", read(t, again.Path, "draft.txt"), "a copy made again from its branch gets the files too")
		assert.Equal(t, status, gittest.Run(t, again.Path, "status", "--porcelain"))

		gittest.Write(t, again.Path, map[string]string{"agent.go": "a\n"})
		gittest.Run(t, again.Path, "add", "agent.go")
		commitTree := gittest.Run(t, again.Path, "write-tree")
		delivered := gittest.Run(t, repo, "commit-tree", "-p", headCommit, "-m", "agent", commitTree)
		gittest.Run(t, repo, "update-ref", "refs/heads/"+got.Branch, delivered)
		require.NoError(t, os.RemoveAll(again.Path))
		again, err = w.Worktree(ctx, repo, "tsk_05", "Task", "")
		require.NoError(t, err)
		assert.Equal(t, "a\n", read(t, again.Path, "agent.go"))
		assert.Equal(t, "d\n", read(t, again.Path, "draft.txt"), "a delivery commit on the branch keeps the files")
		assert.Equal(t, "v2\n", read(t, again.Path, "app.go"))

		gittest.Write(t, again.Path, map[string]string{"app.go": "agent\n"})
		gittest.Run(t, again.Path, "add", "app.go")
		commitTree = gittest.Run(t, again.Path, "write-tree")
		delivered = gittest.Run(t, repo, "commit-tree", "-p", headCommit, "-m", "agent", commitTree)
		gittest.Run(t, repo, "update-ref", "refs/heads/"+got.Branch, delivered)
		require.NoError(t, os.RemoveAll(again.Path))
		_, err = w.Worktree(ctx, repo, "tsk_05", "Task", "")
		require.ErrorContains(t, err, "both change app.go", "an overlap is refused rather than dropping the person's edit")
		assert.NoDirExists(t, again.Path)

		w = Worktrees{Snapshot: func(context.Context, string, string) (*Base, error) { return nil, nil }}
		got, err = w.Worktree(ctx, repo, "tsk_06", "Task", "")
		require.NoError(t, err)
		assert.Equal(t, &head, got.Base)
		assert.True(t, got.FromHead)
		assert.NoFileExists(t, filepath.Join(got.Path, "draft.txt"))
	})

	t.Run("starts from a branch's tip, without the folder's uncommitted files", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		gittest.Run(t, repo, "checkout", "-q", "-b", "feature")
		gittest.Write(t, repo, map[string]string{"feature.txt": "f\n"})
		tip := gittest.Commit(t, repo, "feature")
		gittest.Run(t, repo, "checkout", "-q", "master")
		gittest.Write(t, repo, map[string]string{"draft.txt": "d\n"})

		snapshots := 0
		w := Worktrees{Snapshot: func(context.Context, string, string) (*Base, error) { snapshots++; return nil, nil }}
		got, err := w.Worktree(ctx, repo, "tsk_b1", "Task", "feature")
		require.NoError(t, err)
		assert.Equal(t, &Base{Commit: tip, Tree: gittest.Run(t, repo, "rev-parse", "feature^{tree}"), Start: tip,
			Branch: "feature"}, got.Base)
		assert.False(t, got.FromHead)
		assert.Zero(t, snapshots)
		assert.FileExists(t, filepath.Join(got.Path, "feature.txt"))
		assert.NoFileExists(t, filepath.Join(got.Path, "draft.txt"))

		_, err = w.Worktree(ctx, repo, "tsk_b2", "Task", "gone")
		require.ErrorIs(t, err, ErrNoBranch)
		assert.NoDirExists(t, filepath.Join(repo, ".desklet", "worktrees", "tsk_b2"))

		require.NoError(t, os.RemoveAll(got.Path))
		gittest.Run(t, repo, "branch", "-D", "feature")
		again, err := w.Worktree(ctx, repo, "tsk_b1", "Task", "feature")
		require.NoError(t, err, "the task's own branch wins over a start branch that is gone")
		assert.Equal(t, tip, gittest.Run(t, again.Path, "rev-parse", "HEAD"))
	})

	t.Run("a pull request follow-up starts at the fetched head, ahead of the local branch", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		local := gittest.Run(t, repo, "rev-parse", "HEAD")
		gittest.Write(t, repo, map[string]string{"theirs.txt": "a reviewer's commit\n"})
		head := gittest.Commit(t, repo, "theirs")
		gittest.Run(t, repo, "reset", "-q", "--hard", local)

		var w Worktrees
		got, err := w.WorktreeAt(ctx, repo, "tsk_c1", "Task", "master", head)
		require.NoError(t, err)
		assert.Equal(t, &Base{Commit: head, Tree: gittest.Run(t, repo, "rev-parse", head+"^{tree}"), Start: head,
			Branch: "master"}, got.Base)
		assert.FileExists(t, filepath.Join(got.Path, "theirs.txt"))
		assert.Equal(t, local, gittest.Run(t, repo, "rev-parse", "master"), "the person's branch stays where it was")
	})

	t.Run("refuses a new copy without room, before any snapshot", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		gittest.Write(t, repo, map[string]string{"big.bin": strings.Repeat("x", 3000)})
		gittest.Commit(t, repo, "big")

		snapshots := 0
		free := uint64(1 << 40)
		w := Worktrees{MaxCopies: 2, Margin: 1000, FreeSpace: func(string) (uint64, error) { return free, nil },
			Snapshot: func(context.Context, string, string) (*Base, error) { snapshots++; return nil, nil }}
		_, err := w.Worktree(ctx, repo, "tsk_1", "One", "")
		require.NoError(t, err)
		_, err = w.Worktree(ctx, repo, "tsk_2", "Two", "")
		require.NoError(t, err)

		_, err = w.Worktree(ctx, repo, "tsk_3", "Three", "")
		require.ErrorContains(t, err, "the folder already has 2 copies of tasks")
		again, err := w.Worktree(ctx, repo, "tsk_2", "Two", "")
		require.NoError(t, err, "an existing copy is reused at the cap")
		assert.Equal(t, filepath.Join(repo, ".desklet", "worktrees", "tsk_2"), again.Path)

		w.MaxCopies, free = 10, 4000
		_, err = w.Worktree(ctx, repo, "tsk_4", "Four", "")
		require.ErrorContains(t, err, "a copy needs about 0.0 GB of free space and the disk has 0.0 GB")
		assert.Equal(t, 2, snapshots)
		assert.NoDirExists(t, filepath.Join(repo, ".desklet", "worktrees", "tsk_4"))

		free = 5000
		_, err = w.Worktree(ctx, repo, "tsk_4", "Four", "")
		require.NoError(t, err, "the checkout plus the margin fits")
	})

	t.Run("concurrent adds in one repository", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)

		var w Worktrees
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, id := range []string{"tsk_a", "tsk_b"} {
			wg.Go(func() {
				_, errs[i] = w.Worktree(ctx, repo, id, "Same title", "")
			})
		}
		wg.Wait()

		require.NoError(t, errs[0])
		require.NoError(t, errs[1])
		assert.Contains(t, gittest.Run(t, repo, "branch", "--list", "desklet/*"), "desklet/same-title-tsk_a")
	})
}

func TestWorktrees_Worktree_attributes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := gittest.Repo(t, true)
	head := gittest.Run(t, repo, "rev-parse", "HEAD")
	w := Worktrees{Recorded: func(string) (Base, bool) { return Base{Commit: head, Start: head}, true }}
	cp, err := w.Worktree(ctx, repo, "tsk_03", "Task", "")
	require.NoError(t, err)
	gittest.Write(t, cp.Path, map[string]string{".gitattributes": "README.md filter=mark\n", "README.md": "agent\n"})
	gittest.Commit(t, cp.Path, "agent")
	marker := gittest.Filters(t, repo)
	require.NoError(t, os.RemoveAll(cp.Path))

	again, err := w.Worktree(ctx, repo, "tsk_03", "Task", "")
	require.NoError(t, err)
	assert.Equal(t, cp.Branch, again.Branch)
	assert.NoFileExists(t, marker, "the branch's own .gitattributes picked the person's smudge filter")
	assert.Equal(t, "agent\n", read(t, again.Path, "README.md"))
}

func TestWorktrees_Remove(t *testing.T) {
	ctx := context.Background()
	idle := func() bool { return false }

	canary := func(t *testing.T) string {
		dir := filepath.Join(t.TempDir(), "canary")
		require.NoError(t, os.Mkdir(dir, 0o700))
		for i := range 5 {
			require.NoError(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("c%d", i)), []byte("keep"), 0o600))
		}
		return dir
	}
	assertIntact := func(t *testing.T, dir string) {
		t.Helper()
		for i := range 5 {
			assert.FileExists(t, filepath.Join(dir, fmt.Sprintf("c%d", i)))
		}
	}
	assertGone := func(t *testing.T, repo string, cp Copy) {
		t.Helper()
		assert.NoDirExists(t, cp.Path)
		assert.NotContains(t, gittest.Run(t, repo, "worktree", "list"), cp.Path)
		assert.Empty(t, gittest.Run(t, repo, "branch", "--list", cp.Branch))
	}

	t.Run("the copy and its branch are gone", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		var w Worktrees
		cp, err := w.Worktree(ctx, repo, "tsk_r1", "Task", "")
		require.NoError(t, err)

		removed, err := w.Remove(ctx, repo, cp, idle)
		require.NoError(t, err)
		assert.True(t, removed)
		assertGone(t, repo, cp)
	})

	t.Run("a copy git records with relative paths is removed", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		gittest.Run(t, repo, "config", "worktree.useRelativePaths", "true")
		var w Worktrees
		cp, err := w.Worktree(ctx, repo, "tsk_r3", "Task", "")
		require.NoError(t, err)

		removed, err := w.Remove(ctx, repo, cp, idle)
		require.NoError(t, err)
		assert.True(t, removed)
		assertGone(t, repo, cp)
	})

	t.Run("a copy left on the person's branch is removed by its recorded branch", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		gittest.Run(t, repo, "branch", "feature")
		tip := gittest.Run(t, repo, "rev-parse", "feature")
		var w Worktrees
		cp, err := w.Worktree(ctx, repo, "tsk_r6", "Task", "")
		require.NoError(t, err)
		gittest.Run(t, cp.Path, "checkout", "feature")

		removed, err := w.Remove(ctx, repo, cp, idle)
		require.NoError(t, err)
		assert.True(t, removed)
		assertGone(t, repo, cp)
		assert.Equal(t, tip, gittest.Run(t, repo, "rev-parse", "feature"))
		gittest.Run(t, repo, "checkout", "feature")
	})

	t.Run("a branch outside desklet/ is refused", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		gittest.Run(t, repo, "branch", "feature")
		var w Worktrees
		cp, err := w.Worktree(ctx, repo, "tsk_r7", "Task", "")
		require.NoError(t, err)

		_, err = w.Remove(ctx, repo, Copy{Path: cp.Path, Branch: "feature"}, idle)
		require.Error(t, err)
		assert.DirExists(t, cp.Path)
		assert.NotEmpty(t, gittest.Run(t, repo, "branch", "--list", "feature"))
	})

	t.Run("a planted lock does not keep the copy", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		var w Worktrees
		cp, err := w.Worktree(ctx, repo, "tsk_r2", "Task", "")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "worktrees", "tsk_r2", "locked"), []byte("mine"), 0o600))

		removed, err := w.Remove(ctx, repo, cp, idle)
		require.NoError(t, err)
		assert.True(t, removed)
		assertGone(t, repo, cp)
	})

	t.Run("a folder rebuilt at a removed copy's path is never walked", func(t *testing.T) {
		t.Parallel()
		repo := gittest.Repo(t, true)
		var w Worktrees
		cp, err := w.Worktree(ctx, repo, "tsk_r5", "Task", "")
		require.NoError(t, err)
		link, err := os.ReadFile(filepath.Join(cp.Path, ".git"))
		require.NoError(t, err)

		require.NoError(t, os.RemoveAll(cp.Path))
		require.NoError(t, os.Mkdir(cp.Path, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(cp.Path, ".git"), link, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(cp.Path, "victim"), []byte("keep"), 0o600))

		require.NoError(t, dropRecord(ctx, repo, cp.Path))
		assert.FileExists(t, filepath.Join(cp.Path, "victim"))
		assert.NotContains(t, gittest.Run(t, repo, "worktree", "list"), cp.Path)
	})

	t.Run("a link to outside inside the copy", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			t.Skip("links need privileges on Windows")
		}
		repo := gittest.Repo(t, true)
		outside := canary(t)
		var w Worktrees
		cp, err := w.Worktree(ctx, repo, "tsk_r3", "Task", "")
		require.NoError(t, err)
		require.NoError(t, os.Symlink(outside, filepath.Join(cp.Path, "out")))

		_, err = w.Remove(ctx, repo, cp, idle)
		require.NoError(t, err)
		assertIntact(t, outside)
		assertGone(t, repo, cp)
	})

	t.Run("a folder swapped for a link while removing", func(t *testing.T) {
		if fi, err := os.Stat("/dev/shm"); err == nil && fi.IsDir() {
			// overlay and disk renames are too slow to land between git's lstat and opendir
			t.Setenv("TMPDIR", "/dev/shm")
		}
		if err := exchange(t.TempDir(), t.TempDir()); errors.Is(err, errors.ErrUnsupported) {
			t.Skip("the swap race runs on Linux only: on macOS it deadlocks APFS")
		}

		for round := range 50 {
			repo := gittest.Repo(t, true)
			outside := canary(t)
			var w Worktrees
			cp, err := w.Worktree(ctx, repo, "tsk_swap", "Task", "")
			require.NoError(t, err)

			stop := swapper(t, cp.Path, outside, 4)
			_, _ = w.Remove(ctx, repo, cp, idle)
			stop()

			for i := range 5 {
				require.FileExists(t, filepath.Join(outside, fmt.Sprintf("c%d", i)), "round %d", round)
			}
		}
	})
}

func swapper(t *testing.T, copyDir, target string, n int) (stop func()) {
	for i := range n {
		d := filepath.Join(copyDir, fmt.Sprintf("d%d", i))
		require.NoError(t, os.Mkdir(d, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(d, "f"), []byte("x"), 0o600))
		require.NoError(t, os.Symlink(target, filepath.Join(copyDir, fmt.Sprintf("l%d", i))))
	}

	done := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		d, l := filepath.Join(copyDir, fmt.Sprintf("d%d", i)), filepath.Join(copyDir, fmt.Sprintf("l%d", i))
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				if exchange(d, l) != nil {
					return
				}
			}
		})
	}
	return func() {
		close(done)
		wg.Wait()
	}
}

func TestBranchName(t *testing.T) {
	tests := []struct {
		taskID, title, want string
	}{
		{taskID: "tsk_01J9ZXQ4", title: "Fix the hero on mobile", want: "desklet/fix-the-hero-on-mobile-J9ZXQ4"},
		{taskID: "tsk_01J9ZXQ4", title: "?!*", want: "desklet/task-J9ZXQ4"},
		{taskID: "tsk_1", title: "  Ünïcode -- and   spaces  ", want: "desklet/n-code-and-spaces-tsk_1"},
		{taskID: "tsk_01J9ZXQ4", title: "a very long title that goes on and on - past forty characters",
			want: "desklet/a-very-long-title-that-goes-on-and-on-pa-J9ZXQ4"},
	}
	for _, tc := range tests {
		t.Run(tc.title, func(t *testing.T) {
			assert.Equal(t, tc.want, branchName(tc.taskID, tc.title))
		})
	}
}
