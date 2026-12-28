package cli

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/hoststate"
)

func TestHostFolderRemoveCommand_Execute(t *testing.T) {
	t.Parallel()
	landing, docs, own := t.TempDir(), t.TempDir(), t.TempDir()
	setup := func(t *testing.T) (Common, hostEnv) {
		c, env := hostCommon(t, nil)
		_, err := env.dir.UpdateConfig(t.Context(), func(cfg *hoststate.Config) error {
			cfg.Folders = []hoststate.Folder{{Path: landing, Label: "landing"}, {Path: docs, Label: "docs"},
				{Path: own, Label: "Desklet", InPlace: true, Own: true}}
			return nil
		})
		require.NoError(t, err)
		return c, env
	}
	labels := func(t *testing.T, dir *hoststate.Dir) []string {
		cfg, err := dir.LoadConfig()
		require.NoError(t, err)
		out := make([]string, 0, len(cfg.Folders))
		for _, f := range cfg.Folders {
			out = append(out, f.Label)
		}
		return out
	}

	tests := []struct {
		name string
		ref  string
		json bool
		run  *hoststate.Run
		left []string
		err  string
	}{
		{name: "by label", ref: "Landing", left: []string{"docs", "Desklet"}},
		{name: "by path", ref: docs, left: []string{"landing", "Desklet"}},
		{name: "json", ref: "docs", json: true, left: []string{"landing", "Desklet"}},
		{name: "unknown", ref: "blog", left: []string{"landing", "docs", "Desklet"}, err: `no folder "blog"`},
		{name: "the computer's own folder", ref: "desklet", left: []string{"landing", "docs", "Desklet"},
			err: "the computer's own folder"},
		{name: "a run works in it", ref: "landing", left: []string{"landing", "docs", "Desklet"}, err: "an agent is working in landing",
			run: &hoststate.Run{Run: "run_1", Cwd: filepath.Join(landing, ".desklet", "worktrees", "tsk_1")}},
		{name: "a run works in another folder", ref: "landing", left: []string{"docs", "Desklet"},
			run: &hoststate.Run{Run: "run_1", Cwd: docs}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, env := setup(t)
			c.JSON = tc.json
			if tc.run != nil {
				tc.run.StartedAt = time.Now()
				require.NoError(t, env.dir.SaveRun(*tc.run))
			}

			err := runCmd(c, &HostFolderRemoveCommand{Args: HostFolderRefArgs{Folder: tc.ref}})
			switch {
			case tc.err != "":
				require.ErrorContains(t, err, tc.err)
			case tc.json:
				require.NoError(t, err)
				var got folderChangeView
				require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got))
				assert.Equal(t, "docs", got.Folder.Label)
			default:
				require.NoError(t, err)
				assert.Contains(t, stdout(c), "Removed ")
			}
			assert.Equal(t, tc.left, labels(t, env.dir))
		})
	}
}
