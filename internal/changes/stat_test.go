package changes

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

func TestStat(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	gittest.Write(t, dir, map[string]string{"a.txt": "aaa\n", "b.txt": "b\n", "gone.txt": "x\n", ".git/HEAD": "ref\n"})

	before, err := Stat(ctx, Opts{Dir: dir})
	require.NoError(t, err)

	gittest.Write(t, dir, map[string]string{"b.txt": "c\n", "new.txt": "n\n", ".git/HEAD": "moved\n"})
	// Windows has no ctime here and may keep the mtime of a rewrite within one clock tick
	moved := time.Unix(1_000_000_000, 0)
	require.NoError(t, os.Chtimes(filepath.Join(dir, "b.txt"), moved, moved))
	require.NoError(t, os.Remove(filepath.Join(dir, "gone.txt")))
	after, err := Stat(ctx, Opts{Dir: dir})
	require.NoError(t, err)
	assert.Equal(t, []string{"b.txt", "gone.txt", "new.txt"}, Changed(before, after))

	t.Run("a write that restores mtime", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("no ctime on windows")
		}
		full := filepath.Join(dir, "a.txt")
		fi, err := os.Stat(full)
		require.NoError(t, err)

		require.NoError(t, os.WriteFile(full, []byte("bbb\n"), 0o600))
		require.NoError(t, os.Chtimes(full, fi.ModTime(), fi.ModTime()))

		later, err := Stat(ctx, Opts{Dir: dir})
		require.NoError(t, err)
		assert.Equal(t, []string{"a.txt"}, Changed(after, later))
	})
	t.Run("a folder past the entry cap", func(t *testing.T) {
		_, err := Stat(ctx, Opts{Dir: dir, MaxEntries: 2})
		assert.ErrorIs(t, err, ErrTooLarge)
	})
}
