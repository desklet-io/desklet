package hoststate

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLogWriter_Write(t *testing.T) {
	t.Parallel()

	read := func(p string) string {
		data, err := os.ReadFile(p)
		require.NoError(t, err)
		return string(data)
	}

	t.Run("rotates and keeps three files", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "host.log")
		w := NewLogWriter(path, 10, 3)
		for _, line := range []string{"first\n", "second\n", "third\n", "fourth\n", "fifth\n"} {
			_, err := w.Write([]byte(line))
			require.NoError(t, err)
		}

		assert.Equal(t, "fifth\n", read(path))
		assert.Equal(t, "fourth\n", read(path+".1"))
		assert.Equal(t, "third\n", read(path+".2"))
		_, err := os.Stat(path + ".3")
		assert.ErrorIs(t, err, os.ErrNotExist, "only three files are kept")

		require.NoError(t, w.Close())
		reopened := NewLogWriter(path, 10, 3)
		t.Cleanup(func() { _ = reopened.Close() })
		_, err = reopened.Write([]byte("sixth\n"))
		require.NoError(t, err)
		assert.Equal(t, "sixth\n", read(path), "a reopened writer counts the existing size")
	})

	t.Run("a symlink at the log path is refused", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks need privileges on Windows")
		}
		dir := t.TempDir()
		target, path := filepath.Join(dir, "target"), filepath.Join(dir, "host.log")
		require.NoError(t, os.WriteFile(target, []byte("keep"), 0o600))
		require.NoError(t, os.Symlink(target, path))

		w := NewLogWriter(path, 10, 3)
		t.Cleanup(func() { _ = w.Close() })
		_, err := w.Write([]byte("x\n"))
		require.Error(t, err)
		assert.Equal(t, "keep", read(target))
	})
}

func TestOpenRunLog(t *testing.T) {
	t.Parallel()

	d, err := Open(t.TempDir())
	require.NoError(t, err)
	path, err := d.RunLogPath("run_1")
	require.NoError(t, err)

	f, left, err := OpenRunLog(path, 10)
	require.NoError(t, err)
	assert.Equal(t, int64(10), left)
	_, err = f.WriteString("0123456789")
	require.NoError(t, err)
	require.NoError(t, f.Close())

	f, left, err = OpenRunLog(path, 10)
	require.NoError(t, err)
	assert.Equal(t, int64(10), left, "a full log is kept as the older one and a new one starts")
	_, err = f.WriteString("next")
	require.NoError(t, err)
	require.NoError(t, f.Close())

	f, left, err = OpenRunLog(path, 10)
	require.NoError(t, err)
	assert.Equal(t, int64(6), left, "a log below the limit is appended to")
	require.NoError(t, f.Close())

	kept, err := os.ReadFile(path + ".1")
	require.NoError(t, err)
	assert.Equal(t, "0123456789", string(kept))

	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	target := filepath.Join(t.TempDir(), "target")
	require.NoError(t, os.WriteFile(target, []byte("keep"), 0o600))
	planted, err := d.RunLogPath("run_2")
	require.NoError(t, err)
	require.NoError(t, os.Symlink(target, planted))
	_, _, err = OpenRunLog(planted, 10)
	require.Error(t, err, "a planted symlink is never followed")
	data, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, "keep", string(data))
}
