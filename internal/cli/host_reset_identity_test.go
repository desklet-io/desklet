package cli

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/hoststate"
)

func TestHostResetIdentityCommand_Execute(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		json    bool
		running bool
		state   string
	}{
		{name: "a stopped host, text", json: false},
		{name: "a stopped host, json", json: true},
		{name: "a running host lets go of the identity first", json: true, running: true, state: hoststate.StateReplaced},
		{name: "a running host waiting to be connected again", json: true, running: true,
			state: hoststate.StateConnectAgain},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, env := hostCommon(t, nil)
			c.JSON = tc.json
			dir := env.dir

			require.NoError(t, dir.Store().Save(credentials.Credentials{Server: "https://desklet.test",
				AccessToken: "a", RefreshToken: "r", Reconnect: "secret", ExpiresAt: time.Now().Add(time.Hour)}))
			require.NoError(t, dir.SaveSync(hoststate.Sync{HostID: "hst_old", Cursor: 7}))
			require.NoError(t, dir.SaveKey("claude-code", hoststate.Key{Kind: "api_key", Value: "sk-kept"}))
			_, err := dir.UpdateConfig(t.Context(), func(cfg *hoststate.Config) error {
				cfg.Folders = []hoststate.Folder{{Path: env.home, Label: "home"}}
				return nil
			})
			require.NoError(t, err)

			if tc.running {
				unlock, err := dir.Lock()
				require.NoError(t, err)
				t.Cleanup(unlock)
				require.NoError(t, dir.SaveStatus(hoststate.Status{State: tc.state}))
				if tc.state == hoststate.StateReplaced {
					runningHostSaves(t, &c, dir, func() (hoststate.Status, bool) {
						_, err := dir.Store().Load()
						return hoststate.Status{State: hoststate.StateNotConnected}, errors.Is(err, credentials.ErrNotLoggedIn)
					})
				}
			}

			require.NoError(t, runCmd(c, &HostResetIdentityCommand{}))

			_, err = dir.Store().Load()
			require.ErrorIs(t, err, credentials.ErrNotLoggedIn, "the tokens and the reconnect secret are gone")
			s, err := dir.LoadSync()
			require.NoError(t, err)
			assert.Empty(t, s.HostID, "the sync state belonged to the other computer's identity")

			_, ok, err := dir.LoadKey("claude-code")
			require.NoError(t, err)
			assert.True(t, ok, "model keys stay")
			cfg, err := dir.LoadConfig()
			require.NoError(t, err)
			assert.Len(t, cfg.Folders, 1, "folders stay")

			if !tc.json {
				assert.Contains(t, stdout(c), "Run `desklet host connect` to connect it as a computer of its own.")
				return
			}
			var got map[string]any
			require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got))
			assert.Equal(t, map[string]any{"schemaVersion": float64(1), "reset": true, "hostRunning": tc.running}, got)
		})
	}
}
