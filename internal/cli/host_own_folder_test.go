package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/folders/gittest"
	"github.com/desklet-io/desklet/internal/hoststate"
)

func TestCommon_addOwnFolder(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		prepare func(t *testing.T, env hostEnv)
		wantErr string
		wantDir bool
	}{
		{name: "a missing folder is made empty and added", wantDir: true},
		{name: "an empty folder is taken as it is", wantDir: true, prepare: func(t *testing.T, env hostEnv) {
			require.NoError(t, os.Mkdir(filepath.Join(env.home, "Desklet"), 0o755))
		}},
		{name: "a folder that only Finder wrote to is empty", wantDir: true, prepare: func(t *testing.T, env hostEnv) {
			require.NoError(t, os.Mkdir(filepath.Join(env.home, "Desklet"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(env.home, "Desklet", ".DS_Store"), []byte("x"), 0o600))
		}},
		{name: "a folder with files stays the person's", wantErr: "is not empty", wantDir: true,
			prepare: func(t *testing.T, env hostEnv) {
				require.NoError(t, os.Mkdir(filepath.Join(env.home, "Desklet"), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(env.home, "Desklet", "notes.md"), []byte("x"), 0o600))
			}},
		{name: "a home kept in git leaves the folder alone", wantErr: "inside a git repository",
			prepare: func(t *testing.T, env hostEnv) {
				gittest.Run(t, env.home, "init", "-q")
			}},
		{name: "a refused place keeps no folder it made", wantErr: "inside home",
			prepare: func(t *testing.T, env hostEnv) {
				_, err := env.dir.UpdateConfig(t.Context(), func(cfg *hoststate.Config) error {
					cfg.Folders = []hoststate.Folder{{Path: env.home, Label: "home", InPlace: true}}
					return nil
				})
				require.NoError(t, err)
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, env := hostCommon(t, nil)
			if tc.prepare != nil {
				tc.prepare(t, env)
			}

			got, err := c.addOwnFolder(env.dir)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.Nil(t, got)
			} else {
				require.NoError(t, err)
				require.NotNil(t, got)
				assert.Equal(t, hoststate.Folder{Path: filepath.Join(env.home, "Desklet"), Label: "Desklet",
					InPlace: true, Own: true}, *got)
			}
			_, statErr := os.Stat(filepath.Join(env.home, "Desklet"))
			assert.Equal(t, tc.wantDir, statErr == nil)

			cfg, err := env.dir.LoadConfig()
			require.NoError(t, err)
			if tc.wantErr != "" {
				assert.False(t, hasOwnFolder(cfg), "a folder that cannot be taken is not listed")
				return
			}

			again, err := c.addOwnFolder(env.dir)
			require.NoError(t, err)
			assert.Nil(t, again, "a listed folder is not added twice")

			_, err = env.dir.UpdateConfig(t.Context(), func(cfg *hoststate.Config) error {
				cfg.Folders = nil
				return nil
			})
			require.NoError(t, err)
			again, err = c.addOwnFolder(env.dir)
			require.NoError(t, err)
			assert.Equal(t, got, again, "a removed folder comes back at the next start")
		})
	}
}

func TestCommon_addOwnFolder_unknownHome(t *testing.T) {
	c, env := hostCommon(t, nil)
	c.seams.folderRules = func() folders.Rules { return folders.Rules{} }
	t.Chdir(t.TempDir())

	got, err := c.addOwnFolder(env.dir)
	require.ErrorContains(t, err, "home folder is unknown")
	assert.Nil(t, got)

	_, statErr := os.Stat("Desklet")
	assert.True(t, os.IsNotExist(statErr), "no folder is made in the working directory")
}
