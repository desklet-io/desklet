package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/folders/gittest"
	"github.com/desklet-io/desklet/internal/hoststate"
)

func TestHostFolderAddCommand_Execute(t *testing.T) {
	tests := []struct {
		name    string
		path    func(t *testing.T) string
		inPlace bool
		want    hoststate.Folder
	}{
		{name: "a git folder works in copies", path: func(t *testing.T) string { return gittest.Repo(t, true) },
			want: hoststate.Folder{Git: true}},
		{name: "--in-place opts out", path: func(t *testing.T) string { return gittest.Repo(t, true) }, inPlace: true,
			want: hoststate.Folder{Git: true, InPlace: true}},
		{name: "a repository without a commit works in place", path: func(t *testing.T) string { return gittest.Repo(t, false) },
			want: hoststate.Folder{Git: true, InPlace: true}},
		{name: "a folder outside git works in place", path: func(t *testing.T) string { return t.TempDir() },
			want: hoststate.Folder{InPlace: true}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := tc.path(t)
			c, env := hostCommon(t, nil)
			require.NoError(t, runCmd(c, &HostFolderAddCommand{InPlace: tc.inPlace, Args: HostFolderPathArgs{Path: path}}))

			cfg, err := env.dir.LoadConfig()
			require.NoError(t, err)
			require.Len(t, cfg.Folders, 1)
			assert.Equal(t, tc.want.Git, cfg.Folders[0].Git)
			assert.Equal(t, tc.want.InPlace, cfg.Folders[0].InPlace)
		})
	}
}

func TestHostFolderAddCommand_Execute_labels(t *testing.T) {
	repo := gittest.Repo(t, true)
	c, env := hostCommon(t, nil)

	require.NoError(t, runCmd(c, &HostFolderAddCommand{Args: HostFolderPathArgs{Path: repo}}))

	cfg, err := env.dir.LoadConfig()
	require.NoError(t, err)
	label := filepath.Base(repo)
	assert.Equal(t, []hoststate.Folder{{Path: repo, Label: label, Git: true}}, cfg.Folders)
	assert.Equal(t, "Added "+label+" ("+displayPath(repo)+"). Desklet sees it once `desklet host run` "+
		"(or the installed service) runs.\n", stdout(c))

	same, _ := hostCommon(t, nil)
	same.HostDir, same.JSON = env.dir.Root(), true
	other := filepath.Join(t.TempDir(), label)
	require.NoError(t, os.Mkdir(other, 0o700))
	require.NoError(t, runCmd(same, &HostFolderAddCommand{Args: HostFolderPathArgs{Path: other}}))
	var got folderChangeView
	require.NoError(t, json.Unmarshal([]byte(stdout(same)), &got))
	assert.Equal(t, label+"-2", got.Folder.Label, "a derived label is made unique")
	assert.False(t, got.Folder.Git)
	assert.False(t, got.Reported)

	long, _ := hostCommon(t, nil)
	long.HostDir, long.JSON = env.dir.Root(), true
	name := filepath.Join(t.TempDir(), strings.Repeat("é", 70))
	require.NoError(t, os.Mkdir(name, 0o700))
	require.NoError(t, runCmd(long, &HostFolderAddCommand{Args: HostFolderPathArgs{Path: name}}))
	require.NoError(t, json.Unmarshal([]byte(stdout(long)), &got))
	assert.Equal(t, strings.Repeat("é", 64), got.Folder.Label, "a derived label fits the server's limit")
}

func TestHostFolderAddCommand_Execute_refused(t *testing.T) {
	plain := t.TempDir()
	repo := gittest.Repo(t, true)
	nested := filepath.Join(repo, "sub")
	require.NoError(t, os.Mkdir(nested, 0o700))
	linked := gittest.Repo(t, true)
	require.NoError(t, os.Symlink("..", filepath.Join(linked, ".desklet")))
	tools := t.TempDir()
	reversed := t.TempDir() + string(filepath.Separator) + "fix\u202egnp"
	require.NoError(t, os.Mkdir(reversed, 0o700))

	tests := []struct {
		name string
		cmd  func(home string) HostFolderAddCommand
		err  string
	}{
		{name: "the home folder", cmd: func(home string) HostFolderAddCommand {
			return HostFolderAddCommand{Args: HostFolderPathArgs{Path: home}}
		}, err: "your home folder"},
		{name: "a nested folder", cmd: func(string) HostFolderAddCommand {
			return HostFolderAddCommand{Args: HostFolderPathArgs{Path: nested}}
		}, err: "inside repo"},
		{name: "a taken label", cmd: func(string) HostFolderAddCommand {
			return HostFolderAddCommand{Label: "REPO", Args: HostFolderPathArgs{Path: plain}}
		}, err: `the label "REPO" is taken`},
		{name: "a label the server refuses", cmd: func(string) HostFolderAddCommand {
			return HostFolderAddCommand{Label: strings.Repeat("a", 65), Args: HostFolderPathArgs{Path: plain}}
		}, err: "at most 64 characters"},
		{name: "a label that is not text", cmd: func(string) HostFolderAddCommand {
			return HostFolderAddCommand{Label: "\xff", Args: HostFolderPathArgs{Path: plain}}
		}, err: "the label is not valid text"},
		{name: "a linked .desklet", cmd: func(string) HostFolderAddCommand {
			return HostFolderAddCommand{Args: HostFolderPathArgs{Path: linked}}
		}, err: "is a link: replace it with a folder"},
		{name: "a folder the service runs programs from", cmd: func(string) HostFolderAddCommand {
			return HostFolderAddCommand{Args: HostFolderPathArgs{Path: tools}}
		}, err: folders.ReasonPrograms},
		{name: "a path the server would refuse in every state report", cmd: func(string) HostFolderAddCommand {
			return HostFolderAddCommand{Args: HostFolderPathArgs{Path: reversed}}
		}, err: "control or text direction characters"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, env := hostCommon(t, nil)
			require.NoError(t, env.dir.SaveService(hoststate.Service{Path: filepath.Join(tools, "bin")}))
			_, err := env.dir.UpdateConfig(t.Context(), func(cfg *hoststate.Config) error {
				cfg.Folders = []hoststate.Folder{{Path: repo, Label: "repo", Git: true}}
				return nil
			})
			require.NoError(t, err)
			cmd := tc.cmd(env.home)

			require.ErrorContains(t, runCmd(c, &cmd), tc.err)
			cfg, err := env.dir.LoadConfig()
			require.NoError(t, err)
			assert.Len(t, cfg.Folders, 1)
		})
	}
}

func TestHostFolderAddCommand_Execute_hostRunning(t *testing.T) {
	t.Parallel()
	c, env := hostCommon(t, nil)
	holdHostLock(t, env.dir)
	runningHostSaves(t, &c, env.dir, func() (hoststate.Status, bool) {
		cfg, err := env.dir.LoadConfig()
		return hoststate.Status{ReportedRevision: cfg.Revision}, err == nil && len(cfg.Folders) == 1
	})

	require.NoError(t, runCmd(c, &HostFolderAddCommand{Args: HostFolderPathArgs{Path: t.TempDir()}}))

	assert.Contains(t, stdout(c), "Reported to Desklet.")
}
