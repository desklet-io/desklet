package hoststate

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/credentials"
)

func TestDir_Open(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "host")
	d, err := Open(root)
	require.NoError(t, err)
	require.NoError(t, d.Store().Save(credentials.Credentials{AccessToken: "at"}))
	require.NoError(t, d.SaveStatus(Status{PID: 1}))

	if runtime.GOOS == "windows" {
		return
	}
	dirs := []string{root, filepath.Join(root, "runs"), filepath.Join(root, "logs", "runs"), filepath.Join(root, "homes")}
	for _, dir := range dirs {
		info, err := os.Stat(dir)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm(), dir)
	}
	for _, f := range []string{"credentials.json", "status.json"} {
		info, err := os.Stat(filepath.Join(root, f))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), f)
	}
}

func TestDir_Lock(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	d1, err := Open(root)
	require.NoError(t, err)
	d2, err := Open(root)
	require.NoError(t, err)

	unlock, err := d1.Lock()
	require.NoError(t, err)

	_, err = d2.Lock()
	require.ErrorIs(t, err, ErrLocked)

	unlock()
	unlock2, err := d2.Lock()
	require.NoError(t, err)
	unlock2()
}

func TestDir_RunTemp(t *testing.T) {
	t.Parallel()

	d, err := Open(t.TempDir())
	require.NoError(t, err)

	for _, tc := range []struct {
		run string
		ok  bool
	}{
		{"run_01JABC", true},
		{"../credentials", false},
		{`run_1\..`, false},
		{"", false},
	} {
		t.Run(tc.run, func(t *testing.T) {
			path, err := d.RunTemp(tc.run)
			if !tc.ok {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, filepath.Join(d.Root(), "tmp", tc.run), path)
		})
		t.Run("offer "+tc.run, func(t *testing.T) {
			assert.Equal(t, tc.ok, ValidID(tc.run))
			tmp, terr := d.OfferTemp(tc.run)
			logPath, lerr := d.OfferLogPath(tc.run)
			if !tc.ok {
				require.Error(t, terr)
				require.Error(t, lerr)
				return
			}
			require.NoError(t, terr)
			require.NoError(t, lerr)
			assert.Equal(t, filepath.Join(d.Root(), "tmp", ".offers", tc.run), tmp)
			assert.Equal(t, filepath.Join(d.Root(), "logs", "offers", tc.run+".log"), logPath)
			assert.DirExists(t, filepath.Dir(logPath))
		})
	}
}

func TestDir_RemoveKeptTemps(t *testing.T) {
	t.Parallel()

	d, err := Open(t.TempDir())
	require.NoError(t, err)

	temps := map[string]string{}
	for run, boot := range map[string]string{"run_now": "boot-now", "run_before": "boot-before"} {
		tmp, err := d.RunTemp(run)
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Join(tmp, "work"), 0o700))
		require.NoError(t, d.KeepRunTemp(run, boot))
		temps[run] = tmp
	}
	store := filepath.Join(d.Root(), "tmp", "apply-1")
	require.NoError(t, os.MkdirAll(store, 0o700))

	require.NoError(t, d.RemoveKeptTemps(func(boot string) bool { return boot == "boot-now" }))
	assert.DirExists(t, temps["run_now"], "a leftover process of this boot may still work in it")
	assert.FileExists(t, temps["run_now"]+".boot")
	assert.NoDirExists(t, temps["run_before"], "a restart ended every process of the run")
	assert.NoFileExists(t, temps["run_before"]+".boot")
	assert.DirExists(t, store, "an apply store holds what a folder's files held before")
}

func TestDir_PruneRunLogs(t *testing.T) {
	t.Parallel()

	d, err := Open(t.TempDir())
	require.NoError(t, err)

	now := time.Now()
	old, err := d.RunLogPath("run_old")
	require.NoError(t, err)
	fresh, err := d.RunLogPath("run_new")
	require.NoError(t, err)
	for _, p := range []string{old, fresh} {
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o600))
	}
	require.NoError(t, os.Chtimes(old, now.Add(-8*24*time.Hour), now.Add(-8*24*time.Hour)))

	require.NoError(t, d.PruneRunLogs(now.Add(-7*24*time.Hour)))
	assert.NoFileExists(t, old)
	assert.FileExists(t, fresh)
}

func TestDir_PruneBases(t *testing.T) {
	t.Parallel()

	d, err := Open(t.TempDir())
	require.NoError(t, err)

	stores := map[string]string{}
	for _, task := range []string{"tsk_recorded", "tsk_busy", "tsk_orphan"} {
		stores[task], err = d.BaseStore(task)
		require.NoError(t, err)
	}
	require.NoError(t, d.SaveWorktree("tsk_recorded", Worktree{Folder: "/repo", Branch: "desklet/x",
		Base: changes.Commit{Commit: "1111111111111111111111111111111111111111"}}))

	require.NoError(t, d.PruneBases(func(task string) bool { return task == "tsk_busy" }))
	assert.DirExists(t, stores["tsk_recorded"], "a recorded copy still needs its base snapshot")
	assert.DirExists(t, stores["tsk_busy"], "a task being set up has no record yet")
	assert.NoDirExists(t, stores["tsk_orphan"], "a store with no copy only holds the person's files")
}

func TestDir_MarkRuntimesChanged(t *testing.T) {
	t.Parallel()

	d, err := Open(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, d.MarkRuntimesChanged())

	info, err := os.Stat(d.RuntimesChanged())
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(d.RuntimesChanged(), old, old))
	require.NoError(t, d.MarkRuntimesChanged())
	info, err = os.Stat(d.RuntimesChanged())
	require.NoError(t, err)
	assert.True(t, info.ModTime().After(old.Add(time.Minute)), "the running host watches the marker's mtime")
}
