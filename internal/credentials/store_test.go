package credentials

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStore_Save(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "desklet")
	s := NewStore(dir)
	want := Credentials{
		Server:       "http://localhost",
		AccessToken:  "at",
		RefreshToken: "rt",
		ExpiresAt:    time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC),
	}
	require.NoError(t, s.Save(want))

	got, err := s.Load()
	require.NoError(t, err)
	assert.Equal(t, want, got)

	data, err := os.ReadFile(filepath.Join(dir, "credentials.json"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"server":"http://localhost","accessToken":"at","refreshToken":"rt",
		"expiresAt":"2026-09-28T12:00:00Z"}`, string(data))

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1)

	if runtime.GOOS == "windows" {
		return
	}
	dirInfo, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())
	fileInfo, err := os.Stat(filepath.Join(dir, "credentials.json"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fileInfo.Mode().Perm())
}

func TestStore_Save_readOnlyFolder(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs unix permissions enforced")
	}
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	err := NewStore(dir).Save(Credentials{AccessToken: "at"})
	require.ErrorIs(t, err, ErrNotWritable)

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestStore_Save_overwritesLooseMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix file modes")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "credentials.json")
	require.NoError(t, os.WriteFile(path, []byte(`{}`), 0o644))
	require.NoError(t, os.Chmod(path, 0o644))

	s := NewStore(dir)
	require.NoError(t, s.Save(Credentials{AccessToken: "new"}))

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	got, err := s.Load()
	require.NoError(t, err)
	assert.Equal(t, "new", got.AccessToken)
}

func TestStore_Load(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		_, err := NewStore(t.TempDir()).Load()
		require.ErrorIs(t, err, ErrNotLoggedIn)
	})
	t.Run("corrupt", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "credentials.json"), []byte("{nope"), 0o600))
		_, err := NewStore(dir).Load()
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrNotLoggedIn)
		assert.Contains(t, err.Error(), "decode credentials")
	})
}

func TestStore_Delete(t *testing.T) {
	s := NewStore(t.TempDir())
	require.NoError(t, s.Save(Credentials{AccessToken: "at"}))
	require.NoError(t, s.Delete())
	_, err := s.Load()
	require.ErrorIs(t, err, ErrNotLoggedIn)
	require.NoError(t, s.Delete())
}

func TestDefaultDir(t *testing.T) {
	t.Run("xdg", func(t *testing.T) {
		xdg := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", xdg)
		dir, err := DefaultDir()
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(xdg, "desklet"), dir)
	})
	t.Run("home", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", "")
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		dir, err := DefaultDir()
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(home, ".config", "desklet"), dir)
	})
}

func TestStore_Lock(t *testing.T) {
	t.Run("second store blocks until the first unlocks", func(t *testing.T) {
		dir := t.TempDir()
		unlock1, err := NewStore(dir).Lock(t.Context())
		require.NoError(t, err)

		acquired := make(chan func(), 1)
		go func() {
			unlock2, err := NewStore(dir).Lock(context.Background())
			if err != nil {
				close(acquired)
				return
			}
			acquired <- unlock2
		}()

		select {
		case <-acquired:
			t.Fatal("second lock acquired while the first is held")
		case <-time.After(200 * time.Millisecond):
		}

		unlock1()
		select {
		case unlock2, ok := <-acquired:
			require.True(t, ok, "second lock failed")
			unlock2()
		case <-time.After(time.Minute):
			t.Fatal("second lock not acquired after unlock")
		}
	})
	t.Run("missing dir is created", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "a", "b")
		unlock, err := NewStore(dir).Lock(t.Context())
		require.NoError(t, err)
		defer unlock()
		info, err := os.Stat(dir)
		require.NoError(t, err)
		assert.True(t, info.IsDir())
	})
	t.Run("canceled context", func(t *testing.T) {
		dir := t.TempDir()
		unlock, err := NewStore(dir).Lock(t.Context())
		require.NoError(t, err)
		defer unlock()

		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		_, err = NewStore(dir).Lock(ctx)
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
}
