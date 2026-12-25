package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/hoststate"
)

func TestHostFolderListCommand_Execute(t *testing.T) {
	t.Parallel()
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	other := t.TempDir()

	c, env := hostCommon(t, nil)
	_, err = env.dir.UpdateConfig(t.Context(), func(cfg *hoststate.Config) error {
		cfg.Folders = []hoststate.Folder{
			{Path: filepath.Join(home, "sites", "landing"), Label: "landing", Git: true},
			{Path: other, Label: "scratch", Rules: "[critical]\npaths = [\"a/**\"]\n"},
		}
		return nil
	})
	require.NoError(t, err)

	t.Run("human", func(t *testing.T) {
		require.NoError(t, runCmd(c, &HostFolderListCommand{}))
		lines := stdout(c)
		assert.Regexp(t, `^LABEL\s+PATH\s+GIT\s+WORKS\s+RULES\n`, lines)
		assert.Regexp(t, `\nlanding\s+~/sites/landing\s+yes\s+separate copy\s+-\n`, lines)
		assert.Regexp(t, `\nscratch\s+\S+\s+no\s+in place\s+local\n`, lines)
	})

	t.Run("json", func(t *testing.T) {
		jc, _ := hostCommon(t, nil)
		jc.HostDir, jc.JSON = env.dir.Root(), true
		require.NoError(t, runCmd(jc, &HostFolderListCommand{}))

		var got struct {
			Folders []folderView `json:"folders"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout(jc)), &got))
		assert.Equal(t, []folderView{
			{Path: "~/sites/landing", Label: "landing", Git: true},
			{Path: other, Label: "scratch", InPlace: true, Rules: "local"},
		}, got.Folders)
	})

	t.Run("empty", func(t *testing.T) {
		ec, _ := hostCommon(t, nil)
		require.NoError(t, runCmd(ec, &HostFolderListCommand{}))
		assert.Equal(t, "No folders yet: add one with `desklet host folder add <path>`.\n", stdout(ec))
	})
}
