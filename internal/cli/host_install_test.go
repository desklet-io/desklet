package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
)

func TestHostInstallCommand_Execute(t *testing.T) {
	srv := fakedesklet.New(t, fakedesklet.Opts{})

	t.Run("before connect", func(t *testing.T) {
		c, env := hostCommon(t, nil)
		err := runCmd(c, &HostInstallCommand{MaxRuns: 2})
		_, ok := errors.AsType[*hostAuthError](err)
		require.True(t, ok, "got %v", err)
		assert.NoFileExists(t, filepath.Join(env.home, "systemd", "user", "desklet-host.service"))
	})

	t.Run("arguments", func(t *testing.T) {
		c, env := hostCommon(t, nil)
		c.JSON = true
		connectHost(t, srv, env.dir)
		require.NoError(t, runCmd(c, &HostInstallCommand{MaxRuns: 5, KeepAwake: true}))

		var got hostInstallView
		require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got))
		unitPath := filepath.Join(env.home, "systemd", "user", "desklet-host.service")
		assert.Equal(t, hostInstallView{Installed: true, Service: unitPath, Log: env.dir.LogPath()}, got)

		unit, err := os.ReadFile(unitPath)
		require.NoError(t, err)
		assert.Contains(t, string(unit), " host run --service --host-dir ")
		assert.Contains(t, string(unit), " --max-runs 5 --keep-awake\n")
		svc, err := env.dir.LoadService()
		require.NoError(t, err)
		want, _ := runtimes.SafePath(os.Getenv("PATH"), []string{env.dir.Root()})
		assert.Equal(t, want, svc.Path, "the service gets the filtered PATH")
	})

	folderEnv := func(t *testing.T) (Common, hostEnv, string) {
		t.Helper()
		c, env := hostCommon(t, nil)
		connectHost(t, srv, env.dir)
		folder := t.TempDir()
		_, err := env.dir.UpdateConfig(t.Context(), func(cfg *hoststate.Config) error {
			cfg.Folders = []hoststate.Folder{{Path: folder, Label: "proj"}}
			return nil
		})
		require.NoError(t, err)
		return c, env, folder
	}

	t.Run("PATH inside a folder", func(t *testing.T) {
		c, env, folder := folderEnv(t)
		orig := os.Getenv("PATH")
		t.Setenv("PATH", filepath.Join(folder, "bin")+string(os.PathListSeparator)+orig)
		require.NoError(t, runCmd(c, &HostInstallCommand{MaxRuns: 2}))

		svc, err := env.dir.LoadService()
		require.NoError(t, err)
		assert.NotContains(t, filepath.SplitList(svc.Path), filepath.Join(folder, "bin"))
		assert.Contains(t, c.Stderr.(*bytes.Buffer).String(), filepath.Join(folder, "bin"))
	})

	for _, link := range []bool{false, true} {
		t.Run(fmt.Sprintf("exe inside a folder, through a link %v", link), func(t *testing.T) {
			c, env, folder := folderEnv(t)
			exe := filepath.Join(folder, "desklet")
			require.NoError(t, os.WriteFile(exe, nil, 0o755))
			if link {
				onPath := filepath.Join(t.TempDir(), "desklet")
				require.NoError(t, os.Symlink(exe, onPath))
				exe = onPath
			}

			cmd := &HostInstallCommand{MaxRuns: 2, exe: func() (string, error) { return exe, nil }}
			require.ErrorContains(t, runCmd(c, cmd), "which agents can change")
			assert.NoFileExists(t, filepath.Join(env.home, "systemd", "user", "desklet-host.service"))
		})
	}

	t.Run("records the exe", func(t *testing.T) {
		c, env, _ := folderEnv(t)
		exe := filepath.Join(t.TempDir(), "desklet")
		require.NoError(t, os.WriteFile(exe, nil, 0o755))
		require.NoError(t, runCmd(c, &HostInstallCommand{MaxRuns: 2, exe: func() (string, error) { return exe, nil }}))

		svc, err := env.dir.LoadService()
		require.NoError(t, err)
		assert.Equal(t, exe, svc.Exe)
	})
}

func TestHostUninstallCommand_Execute(t *testing.T) {
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	c, env := hostCommon(t, nil)
	connectHost(t, srv, env.dir)
	require.NoError(t, runCmd(c, &HostInstallCommand{MaxRuns: 2}))

	for range 2 {
		c.Stdout = &bytes.Buffer{}
		require.NoError(t, runCmd(c, &HostUninstallCommand{}))
		assert.Contains(t, stdout(c), "Uninstalled")
	}
	assert.NoFileExists(t, filepath.Join(env.home, "systemd", "user", "desklet-host.service"))
	_, err := env.dir.Store().Load()
	assert.NoError(t, err, "the credential stays")
}
