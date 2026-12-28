package runtimes

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/hoststate"
)

func addedFolderBin(t *testing.T, dir *hoststate.Dir) string {
	t.Helper()
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	_, err = dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
		c.Folders = append(c.Folders, hoststate.Folder{Path: folder, Label: "proj"})
		return nil
	})
	require.NoError(t, err)

	bin := filepath.Join(folder, "bin")
	require.NoError(t, os.MkdirAll(bin, 0o755))
	return bin
}

func TestSafePath(t *testing.T) {
	t.Parallel()

	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	at := func(rel string) string { return filepath.Join(base, filepath.FromSlash(rel)) }
	for _, d := range []string{"proj/bin", "proj2/bin", "hostdir/bin", "safe/bin"} {
		require.NoError(t, os.MkdirAll(at(d), 0o755))
	}
	link := at("link")
	require.NoError(t, os.Symlink(at("proj/bin"), link))
	require.NoError(t, os.Symlink(at("proj"), at("projlink")))
	unsafe := []string{at("hostdir"), at("proj")}

	tests := []struct {
		name  string
		entry string
		kept  bool
	}{
		{name: "inside a folder", entry: at("proj/bin")},
		{name: "equal to a folder", entry: at("proj")},
		{name: "a link into a folder", entry: link},
		{name: "a missing folder under a link into a folder", entry: at("projlink/.venv/bin")},
		{name: "relative", entry: "bin"},
		{name: "a sibling with the same prefix is kept", entry: at("proj2/bin"), kept: true},
	}
	if runtime.GOOS == "darwin" {
		tests = append(tests, struct {
			name  string
			entry string
			kept  bool
		}{name: "a case variant of a folder", entry: filepath.Join(base, "PROJ", "bin")})
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first := at("safe/bin")
			kept, dropped := SafePath(strings.Join([]string{first, tt.entry, first}, string(os.PathListSeparator)), unsafe)
			if tt.kept {
				assert.Equal(t, strings.Join([]string{first, tt.entry, first}, string(os.PathListSeparator)), kept)
				assert.Empty(t, dropped)
				return
			}
			assert.Equal(t, first+string(os.PathListSeparator)+first, kept, "order is preserved")
			assert.Equal(t, []string{tt.entry}, dropped)
		})
	}

	t.Run("empty entries are dropped", func(t *testing.T) {
		kept, _ := SafePath(at("safe/bin")+string(os.PathListSeparator)+string(os.PathListSeparator), unsafe)
		assert.Equal(t, at("safe/bin"), kept)
	})
}

func TestAgentWritable_ownFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir, err := hoststate.Open(t.TempDir())
	require.NoError(t, err)

	unsafe, err := AgentWritable(dir)
	require.NoError(t, err)
	kept, _ := SafePath(filepath.Join(home, "Desklet", "tsk_1", "bin"), unsafe)
	assert.Empty(t, kept, "agents write in ~/Desklet even when it is not on the folder list")
}

func TestDetect_agentWritablePath(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("the fake programs are hard links to the test binary")
	}
	claude := claudeSpec()
	dir, err := hoststate.Open(t.TempDir())
	require.NoError(t, err)

	planted := addedFolderBin(t, dir)
	fakeBin(t, planted, "claude", "2.1.305")
	fakeBin(t, planted, "claude-agent-acp", "0.94.1")

	safe, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	fakeBin(t, safe, "claude", "2.1.305")
	fakeBin(t, safe, "claude-agent-acp", "0.94.1")
	fakeBin(t, safe, "node", "22.3.0")

	d := Detect(t.Context(), []Spec{claude}, dir, testEnv(planted+string(os.PathListSeparator)+safe, envAdapterPath+"=1"))[0]

	require.True(t, d.Runnable(), d.Problem)
	assert.Equal(t, filepath.Join(safe, "claude"), d.Program)
	assert.Equal(t, ViaPath, d.Via)
	for _, arg := range d.Launch {
		assert.NotContains(t, arg, planted, "a program an agent can plant is never launched")
	}
}
