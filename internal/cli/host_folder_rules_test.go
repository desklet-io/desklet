package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jessevdk/go-flags"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/hoststate"
)

func TestHostFolderRulesCommand_Execute(t *testing.T) {
	t.Parallel()
	const stored, saved = "[critical]\npaths = [\"payments/**\"]\n", "[flows.checkout]\npaths = [\"cart/**\"]\ncritical = true\n"
	files := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(files, name)
		require.NoError(t, os.WriteFile(p, []byte(text), 0o600))
		return p
	}
	good := write("good.toml", saved)
	broken := write("broken.toml", "[critical]\npaths = [\"a/**\"]\n[thresholds]\nlarge_change_lines = \n")

	tests := []struct {
		name   string
		args   HostFolderRulesArgs
		clear  bool
		want   string
		view   folderRulesView
		stored string
		err    string
		usage  bool
	}{
		{name: "set", args: HostFolderRulesArgs{Folder: "notes", File: good}, want: "Saved the rules of notes",
			view: folderRulesView{Folder: "notes", Rules: saved, Source: "local"}, stored: saved},
		{name: "show", args: HostFolderRulesArgs{Folder: "notes"}, want: stored, stored: stored,
			view: folderRulesView{Folder: "notes", Rules: stored, Source: "local"}},
		{name: "clear", args: HostFolderRulesArgs{Folder: "notes"}, clear: true, want: "built-in patterns only",
			view: folderRulesView{Folder: "notes", Source: "builtin"}},
		{name: "show none", args: HostFolderRulesArgs{Folder: "drafts"}, want: "Built-in patterns only.\n",
			view: folderRulesView{Folder: "drafts", Source: "builtin"}, stored: stored},
		{name: "a parse error keeps the old rules", args: HostFolderRulesArgs{Folder: "notes", File: broken},
			err: "line 4", stored: stored},
		{name: "a git folder", args: HostFolderRulesArgs{Folder: "site", File: good},
			err: "site is a git repository: commit .desklet/review.toml there instead", stored: stored},
		{name: "unknown folder", args: HostFolderRulesArgs{Folder: "blog", File: good}, err: `no folder "blog"`,
			stored: stored},
		{name: "a file and --clear", args: HostFolderRulesArgs{Folder: "notes", File: good}, clear: true,
			err: "give a file or --clear, not both", usage: true, stored: stored},
	}
	for _, tc := range tests {
		modes := []bool{false, true}
		if tc.err != "" {
			modes = modes[:1]
		}
		for _, asJSON := range modes {
			t.Run(tc.name+map[bool]string{true: " json"}[asJSON], func(t *testing.T) {
				t.Parallel()
				c, env := hostCommon(t, nil)
				_, err := env.dir.UpdateConfig(t.Context(), func(cfg *hoststate.Config) error {
					cfg.Folders = []hoststate.Folder{
						{Path: t.TempDir(), Label: "notes", Rules: stored},
						{Path: t.TempDir(), Label: "drafts"},
						{Path: t.TempDir(), Label: "site", Git: true},
					}
					return nil
				})
				require.NoError(t, err)
				c.JSON = asJSON

				err = runCmd(c, &HostFolderRulesCommand{Args: tc.args, Clear: tc.clear})
				cfg, lerr := env.dir.LoadConfig()
				require.NoError(t, lerr)
				assert.Equal(t, tc.stored, cfg.Folders[0].Rules)
				if tc.err != "" {
					require.ErrorContains(t, err, tc.err)
					_, usage := errors.AsType[*flags.Error](err)
					assert.Equal(t, tc.usage, usage, "a usage error exits 2")
					return
				}
				require.NoError(t, err)

				if !asJSON {
					assert.Contains(t, stdout(c), tc.want)
					return
				}
				var got folderRulesView
				require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got))
				assert.Equal(t, tc.view, got)
			})
		}
	}
}
