package folders

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/folders/gittest"
)

type applyCase struct {
	repo string
	cp   Copy
	w    *Worktrees
	opts ApplyOpts
}

func newApplyCase(t *testing.T, mine map[string]string) *applyCase {
	t.Helper()
	ctx := context.Background()

	repo := gittest.Repo(t, true)
	gittest.Write(t, repo, map[string]string{"a.txt": "one\ntwo\nthree\n", "gone.txt": "x\n", "c.txt": "c\n",
		"long.txt": longText})
	gittest.Run(t, repo, "add", ".")
	gittest.Run(t, repo, "commit", "-q", "-m", "files")
	gittest.Write(t, repo, mine)

	store := t.TempDir()
	w := &Worktrees{Store: func(string) (string, error) { return store, nil },
		Snapshot: func(ctx context.Context, repo, store string) (*Base, error) {
			c, start, err := changes.Snapshot(ctx, changes.Opts{Dir: repo, BaseStore: store})
			return &Base{Commit: c.Commit, Tree: c.Tree, Start: start}, err
		}}
	cp, err := w.Worktree(ctx, repo, "tsk_1", "Task", "")
	require.NoError(t, err)

	return &applyCase{repo: repo, cp: cp, w: w, opts: ApplyOpts{Repo: repo, Copy: cp.Path,
		Base: changes.Commit{Commit: cp.Base.Commit, Tree: cp.Base.Tree}, Store: t.TempDir(), BaseStore: store}}
}

func (c *applyCase) agent(t *testing.T, files map[string]string, removed ...string) {
	t.Helper()
	gittest.Write(t, c.cp.Path, files)
	for _, f := range removed {
		require.NoError(t, os.Remove(filepath.Join(c.cp.Path, f)))
	}

	p, err := changes.OpenPrivate(context.Background(), c.cp.Path, t.TempDir(), c.opts.Base.Tree, c.opts.BaseStore)
	require.NoError(t, err)
	c.opts.Reviewed, err = p.Snapshot(context.Background())
	require.NoError(t, err)
}

const longText = "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n"

func read(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	require.NoError(t, err)
	return string(data)
}

func TestApply(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("a conflict changes nothing", func(t *testing.T) {
		t.Parallel()
		c := newApplyCase(t, nil)
		c.agent(t, map[string]string{"a.txt": "one\nagent\nthree\n", "new.txt": "n\n"})
		gittest.Write(t, c.repo, map[string]string{"a.txt": "one\nowner\nthree\n"})

		res := Apply(ctx, c.opts)
		require.Equal(t, ApplyResult{State: ApplyConflict, Files: []string{"a.txt"}}, res)
		assert.Equal(t, "one\nowner\nthree\n", read(t, c.repo, "a.txt"))
		assert.NoFileExists(t, filepath.Join(c.repo, "new.txt"))
	})

	t.Run("an edit saved while the apply is worked out is a conflict, never overwritten", func(t *testing.T) {
		t.Parallel()
		c := newApplyCase(t, nil)
		c.agent(t, map[string]string{"a.txt": "one\nagent\nthree\n", "new.txt": "n\n"})
		folder, err := changes.OpenPrivate(ctx, c.repo, c.opts.Store, c.opts.Base.Tree, c.opts.BaseStore)
		require.NoError(t, err)
		ours, err := folder.Snapshot(ctx)
		require.NoError(t, err)

		gittest.Write(t, c.repo, map[string]string{"a.txt": "one\nsaved\nthree\n", "README.md": "mine\n"})
		in, err := editedSince(ctx, folder, ours, []changes.Change{{Path: "a.txt", OldMode: "100644",
			NewMode: "100644"}, {Path: "new.txt", NewMode: "100644"}})
		require.NoError(t, err)
		assert.Equal(t, []string{"a.txt"}, in)
	})

	t.Run("a file the folder ignores is never overwritten", func(t *testing.T) {
		t.Parallel()
		c := newApplyCase(t, nil)
		c.agent(t, map[string]string{"secret.txt": "agent\n"})
		gittest.Write(t, c.repo, map[string]string{".gitignore": "secret.txt\n", "secret.txt": "mine\n"})

		res := Apply(ctx, c.opts)
		require.Equal(t, ApplyResult{State: ApplyConflict, Files: []string{"secret.txt"}}, res)
		assert.Equal(t, "mine\n", read(t, c.repo, "secret.txt"))
	})

	t.Run("an ignored symlinked folder is never replaced", func(t *testing.T) {
		t.Parallel()
		c := newApplyCase(t, nil)
		c.agent(t, map[string]string{"cache/sub/b.txt": "agent\n"})
		target := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(target, "sub"), 0o750))
		require.NoError(t, os.Symlink(target, filepath.Join(c.repo, "cache")))
		gittest.Write(t, c.repo, map[string]string{".gitignore": "cache\n"})

		res := Apply(ctx, c.opts)
		require.Equal(t, ApplyResult{State: ApplyConflict, Files: []string{"cache/sub/b.txt"}}, res)
		fi, err := os.Lstat(filepath.Join(c.repo, "cache"))
		require.NoError(t, err)
		assert.Equal(t, os.ModeSymlink, fi.Mode()&os.ModeSymlink)
		assert.NoFileExists(t, filepath.Join(target, "sub", "b.txt"))
	})

	t.Run("the copy changed after the review", func(t *testing.T) {
		t.Parallel()
		c := newApplyCase(t, nil)
		c.agent(t, map[string]string{"a.txt": "reviewed\n"})
		gittest.Write(t, c.cp.Path, map[string]string{"a.txt": "later\n"})

		assert.Equal(t, failed(TextChanged), Apply(ctx, c.opts))
		assert.Equal(t, "one\ntwo\nthree\n", read(t, c.repo, "a.txt"))
	})

	t.Run("an object that does not match its id", func(t *testing.T) {
		t.Parallel()
		c := newApplyCase(t, nil)
		c.agent(t, map[string]string{"a.txt": "changed\n"})
		blob := gittest.Run(t, c.repo, "rev-parse", "HEAD:a.txt")
		other := gittest.Run(t, c.repo, "rev-parse", "HEAD:README.md")
		object := func(id string) string { return filepath.Join(c.repo, ".git", "objects", id[:2], id[2:]) }
		data, err := os.ReadFile(object(other))
		require.NoError(t, err)
		require.NoError(t, os.Chmod(object(blob), 0o600))
		require.NoError(t, os.WriteFile(object(blob), data, 0o600))

		assert.Equal(t, failed(TextTampered), Apply(ctx, c.opts))
		assert.Equal(t, "one\ntwo\nthree\n", read(t, c.repo, "a.txt"))
	})

	t.Run("a path Desklet never applies", func(t *testing.T) {
		t.Parallel()
		c := newApplyCase(t, nil)
		c.agent(t, map[string]string{".Desklet/review.toml": "x\n"})

		assert.Equal(t, failed(fmt.Sprintf(textForbidden, ".Desklet/review.toml")), Apply(ctx, c.opts))
		assert.NoFileExists(t, filepath.Join(c.repo, ".Desklet", "review.toml"))
	})

	t.Run("a write failure puts the folder back", func(t *testing.T) {
		t.Parallel()
		if os.Geteuid() == 0 {
			t.Skip("root writes into read-only folders")
		}
		if runtime.GOOS == "windows" {
			t.Skip("a read-only folder mode does not stop writes into it on windows")
		}
		c := newApplyCase(t, map[string]string{"ro/keep.txt": "k\n"})
		c.agent(t, map[string]string{"ro/new.txt": "n\n", "a.txt": "changed\n"}, "gone.txt")
		ro := filepath.Join(c.repo, "ro")
		require.NoError(t, os.Chmod(ro, 0o555))
		t.Cleanup(func() { _ = os.Chmod(ro, 0o755) })

		res := Apply(ctx, c.opts)
		assert.Equal(t, ApplyFailed, res.State)
		assert.Contains(t, res.Error, "nothing was applied")
		assert.False(t, res.Unrestored)
		assert.Equal(t, "one\ntwo\nthree\n", read(t, c.repo, "a.txt"))
		assert.Equal(t, "x\n", read(t, c.repo, "gone.txt"))
	})

	t.Run("a folder that cannot be put back is reported as such", func(t *testing.T) {
		t.Parallel()
		if os.Geteuid() == 0 {
			t.Skip("root writes into read-only folders")
		}
		if runtime.GOOS == "windows" {
			t.Skip("a read-only folder mode does not stop writes into it on windows")
		}
		c := newApplyCase(t, map[string]string{"ro/keep.txt": "k\n"})
		c.agent(t, map[string]string{"ro/keep.txt": "agent\n"})
		ro := filepath.Join(c.repo, "ro")
		require.NoError(t, os.Chmod(ro, 0o555))
		t.Cleanup(func() { _ = os.Chmod(ro, 0o755) })

		res := Apply(ctx, c.opts)
		assert.Equal(t, ApplyFailed, res.State)
		assert.Contains(t, res.Error, "could not be put back")
		assert.True(t, res.Unrestored)
	})

	t.Run("a follow-up after Apply makes a fresh copy at the same path", func(t *testing.T) {
		t.Parallel()
		c := newApplyCase(t, nil)
		c.agent(t, map[string]string{"a.txt": "applied\n"})
		require.Equal(t, ApplyApplied, Apply(ctx, c.opts).State)

		removed, err := c.w.Remove(ctx, c.repo, c.cp, func() bool { return false })
		require.NoError(t, err)
		require.True(t, removed)
		assert.Empty(t, gittest.Run(t, c.repo, "branch", "--list", "desklet/*"))

		again, err := c.w.Worktree(ctx, c.repo, "tsk_1", "Task", "")
		require.NoError(t, err)
		assert.Equal(t, c.cp.Path, again.Path)
		assert.NotNil(t, again.Base, "a fresh copy has a new base")
		assert.Equal(t, "applied\n", read(t, again.Path, "a.txt"))
	})
}

func TestApply_written(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tests := []struct {
		name     string
		mine     map[string]string
		setup    func(t *testing.T, c *applyCase)
		agent    func(t *testing.T, c *applyCase)
		check    func(t *testing.T, c *applyCase)
		posix    bool
		failed   string
		unstaged []string
	}{
		{
			name:     "a rename by the agent merges with the owner's edit",
			unstaged: []string{"a.txt"},
			mine:     map[string]string{"a.txt": "one\nowner\nthree\n"},
			agent: func(t *testing.T, c *applyCase) {
				require.NoError(t, os.Rename(filepath.Join(c.cp.Path, "a.txt"), filepath.Join(c.cp.Path, "b.txt")))
			},
			check: func(t *testing.T, c *applyCase) {
				assert.Equal(t, "one\nowner\nthree\n", read(t, c.repo, "b.txt"))
				assert.NoFileExists(t, filepath.Join(c.repo, "a.txt"))
			},
		},
		{
			name:  "an added symlink",
			posix: true,
			agent: func(t *testing.T, c *applyCase) {
				require.NoError(t, os.Symlink("a.txt", filepath.Join(c.cp.Path, "link")))
			},
			check: func(t *testing.T, c *applyCase) {
				target, err := os.Readlink(filepath.Join(c.repo, "link"))
				require.NoError(t, err)
				assert.Equal(t, "a.txt", target)
			},
		},
		{
			name:  "an executable file",
			posix: true,
			agent: func(t *testing.T, c *applyCase) {
				script := filepath.Join(c.cp.Path, "run.sh")
				require.NoError(t, os.WriteFile(script, []byte("echo hi\n"), 0o755))
			},
			check: func(t *testing.T, c *applyCase) {
				fi, err := os.Stat(filepath.Join(c.repo, "run.sh"))
				require.NoError(t, err)
				assert.NotZero(t, fi.Mode()&0o100)
			},
		},
		{
			name:  "a path with a newline",
			posix: true,
			agent: func(t *testing.T, c *applyCase) {
				gittest.Write(t, c.cp.Path, map[string]string{"two\nlines.txt": "n\n"})
			},
			check: func(t *testing.T, c *applyCase) {
				assert.Equal(t, "n\n", read(t, c.repo, "two\nlines.txt"))
			},
		},
		{
			name: "a CRLF checkout still hashes back to the reviewed object",
			setup: func(t *testing.T, c *applyCase) {
				gittest.Run(t, c.repo, "config", "core.autocrlf", "true")
			},
			agent: func(t *testing.T, c *applyCase) {
				gittest.Write(t, c.cp.Path, map[string]string{"a.txt": "one\nTWO\nthree\n"})
			},
			check: func(t *testing.T, c *applyCase) {
				assert.Equal(t, "one\r\nTWO\r\nthree\r\n", read(t, c.repo, "a.txt"))
			},
		},
		{
			name: "a file that reads back differently once written puts the folder back",
			mine: map[string]string{".gitattributes": "new.txt filter=grow\n"},
			setup: func(t *testing.T, c *applyCase) {
				gittest.Run(t, c.repo, "config", "filter.grow.smudge", "cat; echo grown")
				gittest.Run(t, c.repo, "config", "filter.grow.clean", "cat")
			},
			agent: func(t *testing.T, c *applyCase) {
				gittest.Write(t, c.cp.Path, map[string]string{"new.txt": "n\n", "a.txt": "changed\n"})
			},
			check: func(t *testing.T, c *applyCase) {
				assert.NoFileExists(t, filepath.Join(c.repo, "new.txt"))
				assert.Equal(t, "one\ntwo\nthree\n", read(t, c.repo, "a.txt"))
			},
			failed: textMismatch,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.posix && runtime.GOOS == "windows" {
				t.Skip("needs POSIX file names, links and modes")
			}
			c := newApplyCase(t, tc.mine)
			if tc.setup != nil {
				tc.setup(t, c)
			}
			tc.agent(t, c)
			c.agent(t, nil)

			want := ApplyResult{State: ApplyApplied, Staged: true, Unstaged: tc.unstaged}
			if tc.failed != "" {
				want = failed(tc.failed)
			}
			require.Equal(t, want, Apply(ctx, c.opts))
			tc.check(t, c)
		})
	}
}

func TestApply_attributes(t *testing.T) {
	t.Parallel()
	c := newApplyCase(t, map[string]string{".gitattributes": "*.big filter=pointer\n", "docs/n.md": "n\n"})
	marker := gittest.Filters(t, c.repo)
	c.agent(t, map[string]string{"docs/.gitattributes": "* filter=mark\n", "docs/n.md": "agent\n", "new.big": "data\n"})

	res := Apply(context.Background(), c.opts)
	require.Equal(t, ApplyApplied, res.State, res.Error)
	assert.NoFileExists(t, marker, "the agent's .gitattributes picked the person's filter")
	assert.Equal(t, "agent\n", read(t, c.repo, "docs/n.md"))
	assert.Equal(t, "data\n", read(t, c.repo, "new.big"), "the base's own attributes still apply")
}

func TestApply_staging(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tests := []struct {
		name     string
		mine     map[string]string
		setup    func(t *testing.T, c *applyCase)
		agent    map[string]string
		removed  []string
		unstaged []string
		none     bool
		cached   string
		check    func(t *testing.T, c *applyCase)
	}{
		{
			name: "the agent's new, changed and deleted files are staged, the person's own work stays as it was",
			mine: map[string]string{"notes.txt": "mine\n", "c.txt": "person\n", "d.txt": "person staged\n"},
			setup: func(t *testing.T, c *applyCase) {
				gittest.Run(t, c.repo, "add", "d.txt")
			},
			agent:   map[string]string{"a.txt": "one\nTWO\nthree\n", "new/b.txt": "b\n"},
			removed: []string{"gone.txt"},
			cached:  "M\ta.txt\nA\td.txt\nD\tgone.txt\nA\tnew/b.txt",
			check: func(t *testing.T, c *applyCase) {
				status := gittest.Run(t, c.repo, "status", "--porcelain")
				assert.Contains(t, status, " M c.txt")
				assert.Contains(t, status, "?? notes.txt")
				assert.Equal(t, c.cp.Base.Start, gittest.Run(t, c.repo, "rev-parse", "HEAD"), "the changes stay uncommitted")
			},
		},
		{
			name:   "a file with the person's edit gets only the agent's hunk staged",
			mine:   map[string]string{"long.txt": strings.Replace(longText, "1\n", "person\n", 1)},
			agent:  map[string]string{"long.txt": strings.Replace(strings.Replace(longText, "1\n", "person\n", 1), "12\n", "agent\n", 1)},
			cached: "M\tlong.txt",
			check: func(t *testing.T, c *applyCase) {
				assert.Equal(t, strings.Replace(longText, "12\n", "agent\n", 1), gittest.Run(t, c.repo, "show", ":long.txt")+"\n")
				assert.Contains(t, read(t, c.repo, "long.txt"), "person\n")
			},
		},
		{
			name:     "a hunk next to the person's edit is named, not staged",
			mine:     map[string]string{"a.txt": "one\nperson\nthree\n"},
			agent:    map[string]string{"a.txt": "one\nperson\nTHREE\n", "new.txt": "n\n"},
			unstaged: []string{"a.txt"},
			cached:   "A\tnew.txt",
		},
		{
			name:     "a lone file next to the person's edit is still named",
			mine:     map[string]string{"a.txt": "one\nperson\nthree\n"},
			agent:    map[string]string{"a.txt": "one\nperson\nTHREE\n"},
			unstaged: []string{"a.txt"},
		},
		{
			name: "the repository's whitespace rule does not refuse the agent's lines",
			setup: func(t *testing.T, c *applyCase) {
				gittest.Run(t, c.repo, "config", "apply.whitespace", "error")
			},
			agent:  map[string]string{"a.txt": "one \ntwo\nthree\t\n"},
			cached: "M\ta.txt",
		},
		{
			name: "a busy index stages nothing and does not claim staging",
			setup: func(t *testing.T, c *applyCase) {
				lock := filepath.Join(c.repo, ".git", "index.lock")
				require.NoError(t, os.WriteFile(lock, nil, 0o600))
				t.Cleanup(func() { _ = os.Remove(lock) })
			},
			agent: map[string]string{"a.txt": "one\nTWO\nthree\n", "new.txt": "n\n"},
			none:  true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newApplyCase(t, tc.mine)
			if tc.setup != nil {
				tc.setup(t, c)
			}
			c.agent(t, tc.agent, tc.removed...)

			want := ApplyResult{State: ApplyApplied, Staged: !tc.none, Unstaged: tc.unstaged}
			require.Equal(t, want, Apply(ctx, c.opts))
			for name, text := range tc.agent {
				assert.Equal(t, text, read(t, c.repo, name))
			}

			_ = os.Remove(filepath.Join(c.repo, ".git", "index.lock"))
			assert.Equal(t, tc.cached, gittest.Run(t, c.repo, "diff", "--cached", "--name-status"))
			if tc.check != nil {
				tc.check(t, c)
			}
		})
	}
}
