package changes

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
)

// linux stamps files with a coarse clock, so a write just after time.Now can carry an earlier ctime
func nextFileTime(t *testing.T) int64 {
	t.Helper()
	dir := t.TempDir()
	stamp := func() int64 {
		f, err := os.CreateTemp(dir, "tick")
		require.NoError(t, err)
		require.NoError(t, f.Close())
		fi, err := os.Lstat(f.Name())
		require.NoError(t, err)
		if c := ctime(fi); c != 0 {
			return c
		}
		return fi.ModTime().UnixNano()
	}

	first := stamp()
	var next int64
	require.Eventually(t, func() bool { next = stamp(); return next > first }, time.Minute, time.Millisecond)
	return next
}

func TestFolderBase_End(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	big := strings.Repeat("line\n", maxKeptText/5+1)

	tests := []struct {
		name   string
		before map[string]string
		change func(t *testing.T, dir string)
		want   []File
		counts map[string]int
	}{
		{
			name:   "added, modified and deleted text files",
			before: map[string]string{"a.txt": "1\n2\n3\n", "gone.txt": "x\ny\n"},
			change: func(t *testing.T, dir string) {
				gittest.Write(t, dir, map[string]string{"a.txt": "1\ntwo\n3\n", "sub/new.md": "new\n"})
				require.NoError(t, os.Remove(filepath.Join(dir, "gone.txt")))
			},
			want: []File{
				{Path: "a.txt", Status: StatusModified, Mode: "100644", Added: 1, Removed: 1},
				{Path: "gone.txt", Status: StatusDeleted, Removed: 2},
				{Path: "sub/new.md", Status: StatusAdded, Mode: "100644", Added: 1},
			},
		},
		{
			name:   "a NUL in a JS file keeps its lines",
			before: map[string]string{"index.js": "console.log('hi')\n"},
			change: func(t *testing.T, dir string) {
				gittest.Write(t, dir, map[string]string{"index.js": nulSource})
			},
			want: []File{{Path: "index.js", Status: StatusModified, Mode: "100644", Added: 2}},
		},
		{
			name:   "binary and over 1 MiB files have no lines",
			before: map[string]string{"photo.jpg": "\x00\x01", "big.txt": big},
			change: func(t *testing.T, dir string) {
				gittest.Write(t, dir, map[string]string{"photo.jpg": "\x00\x02", "big.txt": big + "more\n"})
			},
			want: []File{
				{Path: "big.txt", Status: StatusModified, Mode: "100644", Binary: true},
				{Path: "photo.jpg", Status: StatusModified, Mode: "100644", Binary: true},
			},
		},
		{
			name:   "a touched file with the same content is not listed",
			before: map[string]string{"same.txt": "same\n"},
			change: func(t *testing.T, dir string) {
				gittest.Write(t, dir, map[string]string{"same.txt": "same\n"})
				later := time.Now().Add(time.Hour)
				require.NoError(t, os.Chtimes(filepath.Join(dir, "same.txt"), later, later))
			},
		},
		{
			name: "the ignore list is not compared",
			change: func(t *testing.T, dir string) {
				gittest.Write(t, dir, map[string]string{
					".desklet/review.toml":       "version = 1\n",
					"node_modules/x/index.js":    "x\n",
					"pkg/__pycache__/m.pyc":      "x\n",
					".DS_Store":                  "x\n",
					"keep/.venv/bin/python.json": "x\n",
				})
			},
			counts: map[string]int{"node_modules": 1, "pkg/__pycache__": 1, "keep/.venv": 1},
		},
		{
			name:   "edit inside __pycache__",
			before: map[string]string{"app.py": "x = 1\n", "__pycache__/app.pyc": "a", "__pycache__/old.pyc": "b"},
			change: func(t *testing.T, dir string) {
				gittest.Write(t, dir, map[string]string{"__pycache__/app.pyc": "payload"})
			},
			counts: map[string]int{"__pycache__": 1},
		},
		{
			name:   "an executable bit is listed with no lines",
			before: map[string]string{"run.sh": "echo hi\n"},
			change: func(t *testing.T, dir string) {
				if runtime.GOOS == "windows" {
					t.Skip("no executable bit on windows")
				}
				require.NoError(t, os.Chmod(filepath.Join(dir, "run.sh"), 0o755))
			},
			want: []File{{Path: "run.sh", Status: StatusModified, Mode: "100755"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			gittest.Write(t, dir, tc.before)
			base, err := StartFolder(ctx, Opts{Dir: dir, Private: t.TempDir()})
			require.NoError(t, err)
			base.Started = nextFileTime(t)

			tc.change(t, dir)
			set, err := base.End(ctx)
			require.NoError(t, err)
			assert.Equal(t, tc.want, set.Files)
			assert.Equal(t, tc.counts, set.Uncompared)
		})
	}
}

func TestSet_state(t *testing.T) {
	t.Parallel()
	type ender interface {
		End(ctx context.Context) (*Set, error)
	}
	ctx := context.Background()
	tests := []struct {
		name  string
		start func(t *testing.T, dir string) ender
	}{
		{name: "folder", start: func(t *testing.T, dir string) ender {
			base, err := StartFolder(ctx, Opts{Dir: dir, Private: t.TempDir()})
			require.NoError(t, err)
			return base
		}},
		{name: "git", start: func(t *testing.T, dir string) ender {
			return start(t, dir, nil, "")
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := repo(t, map[string]string{"kept.txt": "same\n"})
			base := tc.start(t, dir)
			gittest.Write(t, dir, map[string]string{"a.txt": "one\n"})
			first, err := base.End(ctx)
			require.NoError(t, err)

			later := time.Now().Add(time.Hour)
			require.NoError(t, os.Chtimes(filepath.Join(dir, "kept.txt"), later, later))
			touched, err := base.End(ctx)
			require.NoError(t, err)
			assert.Equal(t, first.State, touched.State, "a touch without a content change is not a change")

			gittest.Write(t, dir, map[string]string{"a.txt": "two\n"})
			second, err := base.End(ctx)
			require.NoError(t, err)
			assert.Equal(t, first.Files, second.Files, "the same line counts")
			assert.NotEqual(t, first.State, second.State, "an edit with the same line counts changes the state")
		})
	}
}

func TestFolderBase_End_symlinkEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on windows")
	}
	ctx := context.Background()
	dir, outside := t.TempDir(), t.TempDir()
	gittest.Write(t, dir, map[string]string{"sub/key.txt": "old\n"})
	gittest.Write(t, outside, map[string]string{"key.txt": "secret\n"})
	base, err := StartFolder(ctx, Opts{Dir: dir, Private: t.TempDir()})
	require.NoError(t, err)

	require.NoError(t, os.RemoveAll(filepath.Join(dir, "sub")))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "sub")))

	_, err = base.End(ctx)
	require.Error(t, err, "a file outside the folder must not be compared or put in the patch")
}

func TestReadContent_swapped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no FIFOs on windows")
	}
	dir := t.TempDir()
	require.NoError(t, exec.Command("mkfifo", filepath.Join(dir, "fifo")).Run())
	gittest.Write(t, dir, map[string]string{"grown.txt": "abcdef"})
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer root.Close()

	_, _, err = readContent(root, "fifo", 0, 4)
	require.Error(t, err, "a FIFO swapped in after the stat must fail, not block the host")

	_, data, err := readContent(root, "grown.txt", 0, 3)
	require.NoError(t, err)
	assert.Equal(t, "abc", string(data), "a file grown after the stat is read only up to the stat size")
}

func TestFolderBase_End_patch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	before := map[string]string{"a.txt": "1\n2\n3\n4\n5\n6\n7\n8\n9\n", "gone.txt": "x\n", "nonl.txt": "a\nb"}
	dir := t.TempDir()
	gittest.Write(t, dir, before)
	clone := t.TempDir()
	gittest.Write(t, clone, before)

	base, err := StartFolder(ctx, Opts{Dir: dir, Private: t.TempDir()})
	require.NoError(t, err)
	gittest.Write(t, dir, map[string]string{"a.txt": "1\n2\n3\n4\nfive\n6\n7\n8\n9\n", "nonl.txt": "a\nc", "x y.txt": "new\n"})
	require.NoError(t, os.Remove(filepath.Join(dir, "gone.txt")))

	set, err := base.End(ctx)
	require.NoError(t, err)
	p, err := set.Patch(ctx, patchOpts(0))
	require.NoError(t, err)

	sections := split(p.Bytes)
	assert.Contains(t, sections["gone.txt"], "deleted file mode 100644\n--- a/gone.txt\n+++ /dev/null\n@@ -1 +0,0 @@\n-x\n")
	assert.Contains(t, sections["nonl.txt"], noNewlineEOF)

	if _, err := exec.LookPath("git"); err != nil {
		return
	}
	patchFile := filepath.Join(t.TempDir(), "run.patch")
	require.NoError(t, os.WriteFile(patchFile, p.Bytes, 0o600))
	out, err := exec.Command("git", "-C", clone, "apply", "--check", patchFile).CombinedOutput()
	require.NoError(t, err, string(out))
}

func TestStartFolder_limits(t *testing.T) {
	ctx := context.Background()

	t.Run("more entries than the cap", func(t *testing.T) {
		dir := t.TempDir()
		gittest.Write(t, dir, map[string]string{"a": "1", "b": "2", "c": "3", "node_modules/d": "4"})

		_, err := StartFolder(ctx, Opts{Dir: dir, Private: t.TempDir(), MaxEntries: 3})
		require.NoError(t, err, "ignored entries do not count")

		gittest.Write(t, dir, map[string]string{"d": "4"})
		_, err = StartFolder(ctx, Opts{Dir: dir, Private: t.TempDir(), MaxEntries: 3})
		require.ErrorIs(t, err, ErrTooLarge)
	})

	t.Run("files past the hash budget keep stat only", func(t *testing.T) {
		dir := t.TempDir()
		gittest.Write(t, dir, map[string]string{"a.txt": "hashed\n", "b.txt": "stated\n"})
		base, err := StartFolder(ctx, Opts{Dir: dir, Private: t.TempDir(), MaxHashBytes: 10})
		require.NoError(t, err)

		later := time.Now().Add(time.Hour)
		for _, name := range []string{"a.txt", "b.txt"} {
			require.NoError(t, os.Chtimes(filepath.Join(dir, name), later, later))
		}

		set, err := base.End(ctx)
		require.NoError(t, err)
		assert.Equal(t, []File{{Path: "b.txt", Status: StatusModified, Mode: "100644", Binary: true}}, set.Files,
			"a touched file with no hash cannot be proven unchanged")
	})
}
