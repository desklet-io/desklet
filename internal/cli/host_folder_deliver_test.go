package cli

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/jessevdk/go-flags"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/hoststate"
)

func TestHostFolderDeliverCommand_Execute(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		args   HostFolderDeliverArgs
		json   bool
		want   string
		stored string
		err    string
		usage  bool
	}{
		{name: "merge only", args: HostFolderDeliverArgs{Folder: "site", Limit: "merge"}, stored: "merge",
			want: "Desklet can merge in site, but not push or open pull requests."},
		{name: "merge only json", args: HostFolderDeliverArgs{Folder: "site", Limit: "merge"}, json: true, stored: "merge"},
		{name: "an unknown limit", args: HostFolderDeliverArgs{Folder: "site", Limit: "force"},
			err: `invalid limit "force": use none, merge, push or pr`, usage: true},
		{name: "a folder outside git", args: HostFolderDeliverArgs{Folder: "notes", Limit: "merge"},
			err: "notes is not a git repository"},
		{name: "unknown folder", args: HostFolderDeliverArgs{Folder: "blog", Limit: "merge"}, err: `no folder "blog"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, env := hostCommon(t, nil)
			_, err := env.dir.UpdateConfig(t.Context(), func(cfg *hoststate.Config) error {
				cfg.Folders = []hoststate.Folder{
					{Path: t.TempDir(), Label: "site", Git: true},
					{Path: t.TempDir(), Label: "notes"},
				}
				return nil
			})
			require.NoError(t, err)
			c.JSON = tc.json

			err = runCmd(c, &HostFolderDeliverCommand{Args: tc.args})
			cfg, lerr := env.dir.LoadConfig()
			require.NoError(t, lerr)
			assert.Equal(t, tc.stored, cfg.Folders[0].Deliver)
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				_, usage := errors.AsType[*flags.Error](err)
				assert.Equal(t, tc.usage, usage, "a usage error exits 2")
				return
			}
			require.NoError(t, err)

			if !tc.json {
				assert.Contains(t, stdout(c), tc.want)
				return
			}
			var got folderDeliverView
			require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got))
			assert.Equal(t, folderDeliverView{Folder: "site", Deliver: tc.stored}, got)
		})
	}
}
