package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
)

func TestHostStatusCommand_Execute(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	spec := protectedRuntime(t, "http://127.0.0.1:1")

	c, env := hostCommon(t, nil)
	spec.ChatGPT = signInChatGPT(t, env.dir, spec.ID)
	c.seams.specs, c.seams.service = []runtimes.Spec{spec}, fakeServices(env.home, "enabled")
	connectHost(t, srv, env.dir)
	allowed := time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)
	_, err = env.dir.UpdateConfig(t.Context(), func(cfg *hoststate.Config) error {
		cfg.Name, cfg.UnprotectedAllowedAt, cfg.Protection.Network = "studio", &allowed, "registries"
		cfg.FullAccessAllowedAt = &allowed
		cfg.Folders = []hoststate.Folder{{Path: filepath.Join(home, "sites", "landing"), Label: "landing", Git: true}}
		return nil
	})
	require.NoError(t, err)
	require.NoError(t, spec.SaveKey(env.dir, gateway.KeyAPI, "fk-secret"))

	started := time.Date(2026, 10, 21, 8, 0, 0, 0, time.UTC)
	synced := started.Add(time.Minute)
	require.NoError(t, env.dir.SaveStatus(hoststate.Status{
		PID: 4242, StartedAt: started, Server: srv.URL(), Host: &hoststate.StatusHost{ID: "hst_7", Name: "studio"},
		LastSyncAt: &synced, LastError: "sync: \x1b[31mtimeout", State: hoststate.StateRunning, MaxRuns: 2,
		Protection: &hoststate.Evaluation{State: hoststate.ProtectionOn, Mechanism: "seatbelt", Network: "registries",
			Read: []string{}, Runtimes: []hoststate.RuntimeProtection{{ID: "fakert", Protected: true, Key: "api_key"}}},
		Runs: []hoststate.StatusRun{{Run: "run_1", Task: "tsk_1", Folder: "fld_1", Runtime: "fakert",
			State: "running", StartedAt: started}},
		UpdateRequired: &hoststate.Update{Version: "test", Minimum: "0.4.0"},
	}))
	holdHostLock(t, env.dir)

	t.Run("human", func(t *testing.T) {
		require.NoError(t, runCmd(c, &HostStatusCommand{}))
		out := stdout(c)
		assert.Contains(t, out, `Computer:   "studio" (hst_7) on `+srv.URL()+"\n")
		assert.Contains(t, out, "Host:       running since "+started.Local().Format(timeLayout)+
			" (pid 4242); starts when you log in\n")
		assert.Contains(t, out, "Update required: this computer runs desklet test; Desklet needs 0.4.0 or newer; "+
			"update desklet the way you installed it\n")
		assert.Contains(t, out, "Last error: sync: [31mtimeout\n", "server strings are cleaned")
		assert.Contains(t, out, "Protection: on: Seatbelt, self-test passed\n")
		assert.Contains(t, out, "Network:    registries: their model and the package registries\n")
		assert.Regexp(t, `\nlanding\s+~/sites/landing\s+yes\s+separate copy\s+-\n`, out)
		assert.Regexp(t, `\nFake runtime\s+1\.2\.3\s+no\s+yes\s+API key\s+Plus, ready\s+built in\s+-\n`, out)
		assert.Regexp(t, `\nrun_1\s+tsk_1\s+fld_1\s+fakert\s+running\s+`, out)
	})

	t.Run("json", func(t *testing.T) {
		jc := c
		jc.Stdout, jc.JSON = &bytes.Buffer{}, true
		require.NoError(t, runCmd(jc, &HostStatusCommand{}))

		var got hostStatusView
		require.NoError(t, json.Unmarshal([]byte(stdout(jc)), &got))
		assert.Equal(t, hostConnectionView{Connected: true, Server: srv.URL(), Name: "studio",
			Host: &hoststate.StatusHost{ID: "hst_7", Name: "studio"}}, got.Connection)
		assert.Equal(t, hostServiceView{Installed: true, Running: true, State: hoststate.StateRunning, PID: 4242,
			Since: &started}, got.Service)
		assert.True(t, got.Protection.Protected)
		assert.Equal(t, &allowed, got.Protection.UnprotectedAllowedAt)
		assert.Equal(t, &allowed, got.Protection.FullAccessAllowedAt)
		assert.Equal(t, "seatbelt", got.Protection.Mechanism)
		assert.Equal(t, "registries", got.Protection.Network)
		assert.Equal(t, []programView{{ID: "fakert", Name: "Fake runtime", Version: "1.2.3", Adapter: runtimes.ViaNative,
			Protected: true, Key: "api_key", ChatGPT: &chatGPTView{Tier: "plus", Ready: true}}}, got.Programs)
		assert.Len(t, got.Runs, 1)
		assert.Equal(t, &hoststate.Update{Version: "test", Minimum: "0.4.0"}, got.UpdateRequired)
	})
}

func TestHostStatusCommand_Execute_notConnected(t *testing.T) {
	t.Parallel()
	c, env := hostCommon(t, nil)
	require.NoError(t, env.dir.SaveStatus(hoststate.Status{PID: 1, State: hoststate.StateRunning,
		Runs: []hoststate.StatusRun{{Run: "run_old"}}}))

	require.NoError(t, runCmd(c, &HostStatusCommand{}))
	out := stdout(c)
	assert.Contains(t, out, "Computer:   not connected: run `desklet host connect`\n")
	assert.Contains(t, out, "Host:       not running; not installed: run `desklet host install`")
	assert.Contains(t, out, "Protection: unavailable: no sandbox here; agents will not start until you run "+
		"`desklet host allow-unprotected`\n")
	assert.NotContains(t, out, "run_old", "a stopped host's last status shows no runs")

	allowed := time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)
	_, err := env.dir.UpdateConfig(t.Context(), func(cfg *hoststate.Config) error {
		cfg.UnprotectedAllowedAt = &allowed
		return nil
	})
	require.NoError(t, err)
	c.Stdout = &bytes.Buffer{}
	require.NoError(t, runCmd(c, &HostStatusCommand{}))
	assert.Contains(t, stdout(c), "Protection: unavailable: no sandbox here; unprotected agents run with your full access "+
		"and take tasks only from you, allowed on "+allowed.Local().Format(timeLayout)+"\n")

	jc, _ := hostCommon(t, nil)
	jc.HostDir, jc.JSON = env.dir.Root(), true
	require.NoError(t, runCmd(jc, &HostStatusCommand{}))
	var got hostStatusView
	require.NoError(t, json.Unmarshal([]byte(stdout(jc)), &got))
	assert.False(t, got.Connection.Connected)
	assert.False(t, got.Service.Running)
	assert.Empty(t, got.Runs)
}
