package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jessevdk/go-flags"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/host"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
	"github.com/desklet-io/desklet/internal/sandbox"
)

func protectedRuntime(t *testing.T, upstream string) runtimes.Spec {
	t.Helper()
	spec := fakeRuntime(t)
	spec.Vendor = &gateway.Vendor{
		Upstream: upstream, KeyHeaders: map[gateway.KeyKind]string{gateway.KeyAPI: "X-Api-Key"},
		Models: gateway.ModelList{Path: "/v1/models"},
	}
	spec.KeyEnv = map[gateway.KeyKind]string{gateway.KeyAPI: "FAKERT_KEY"}
	spec.KeyPrefixes = map[gateway.KeyKind]string{gateway.KeyAPI: "fk-"}
	spec.Home = runtimes.Home{Owned: func(_, _ string, _ runtimes.Prefs) map[string][]byte { return nil }}
	return spec
}

func TestHostProtectionCommand_Execute(t *testing.T) {
	t.Parallel()
	spec := protectedRuntime(t, "http://127.0.0.1:1")
	fresh := hoststate.Evaluation{State: hoststate.ProtectionOn, Mechanism: "seatbelt", Network: "model", Read: []string{},
		Runtimes: []hoststate.RuntimeProtection{{ID: "fakert", Protected: true, Key: "api_key"}}}
	reported := hoststate.Evaluation{State: hoststate.ProtectionOn, Mechanism: "bwrap", Network: "model", Read: []string{},
		Runtimes: []hoststate.RuntimeProtection{{ID: "fakert", Protected: true}}}
	stale := reported
	stale.Network = "open"

	tests := []struct {
		name   string
		status *hoststate.Evaluation
		want   hoststate.Evaluation
	}{
		{name: "no running host: a fresh evaluation", want: fresh},
		{name: "a running host: its report", status: &reported, want: reported},
		{name: "a running host with an older report: a fresh evaluation", status: &stale, want: fresh},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, env := hostCommon(t, nil)
			c.seams.specs, c.JSON, c.seams.reportWait = []runtimes.Spec{spec}, true, 20*time.Millisecond
			c.seams.protection = evaluates(host.Evaluation{State: hoststate.ProtectionOn, Mechanism: "seatbelt"})
			require.NoError(t, spec.SaveKey(env.dir, gateway.KeyAPI, "fk-secret"))
			if tc.status != nil {
				require.NoError(t, env.dir.SaveStatus(hoststate.Status{State: hoststate.StateRunning, Protection: tc.status}))
				holdHostLock(t, env.dir)
			}

			require.NoError(t, runCmd(c, &HostProtectionCommand{}))
			var got hoststate.Evaluation
			require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got))
			assert.Equal(t, tc.want, got)
		})
	}

	t.Run("human", func(t *testing.T) {
		c, _ := hostCommon(t, nil)
		c.seams.specs = []runtimes.Spec{spec}
		c.seams.protection = evaluates(host.Evaluation{State: hoststate.ProtectionOn, Mechanism: "seatbelt"})

		require.NoError(t, runCmd(c, &HostProtectionCommand{}))
		out := stdout(c)
		assert.Contains(t, out, "Protection:  on: Seatbelt, self-test passed\n")
		assert.Contains(t, out, "Network:     model only: agents reach nothing but their model, through this computer\n")
		assert.Contains(t, out, "Read list:   none")
		assert.Regexp(t, `\nFake runtime\s+yes\s+none: run `+"`desklet host login fakert --key`"+`\s+-\n`, out)
	})
}

func TestHostProtectionCommand_change(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		cmd      command
		rule     string
		input    string
		terminal bool
		want     hoststate.Protection
		changed  bool
		err      string
		flagsErr flags.ErrorType
		blocked  bool
	}{
		{name: "off without a terminal", cmd: &HostProtectionOffCommand{},
			err: "desklet host protection off --yes", flagsErr: flags.ErrRequired},
		{name: "open without a terminal", cmd: &HostProtectionNetworkCommand{}, rule: "open",
			err: "desklet host protection network open --yes", flagsErr: flags.ErrRequired},
		{name: "off --yes", cmd: &HostProtectionOffCommand{Yes: true}, want: hoststate.Protection{Off: true}, changed: true},
		{name: "registries without asking", cmd: &HostProtectionNetworkCommand{}, rule: "registries",
			want: hoststate.Protection{Network: "registries"}, changed: true},
		{name: "an unknown rule", cmd: &HostProtectionNetworkCommand{}, rule: "any",
			err: `invalid network rule "any": use model, registries or open`, flagsErr: flags.ErrInvalidChoice},
		{name: "on when on", cmd: &HostProtectionOnCommand{}},
		{name: "on when on, the marker cannot be written", cmd: &HostProtectionOnCommand{}, blocked: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, env := hostCommon(t, nil)
			c.JSON, c.Stdin = true, strings.NewReader(tc.input)
			c.seams.terminal = func() bool { return tc.terminal }
			if cmd, ok := tc.cmd.(*HostProtectionNetworkCommand); ok {
				cmd.Args.Rule = tc.rule
			}
			if tc.blocked {
				require.NoError(t, os.MkdirAll(filepath.Join(env.dir.RuntimesChanged(), "x"), 0o700))
			}

			err := runCmd(c, tc.cmd)
			cfg, cerr := env.dir.LoadConfig()
			require.NoError(t, cerr)
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				if fe, ok := errors.AsType[*flags.Error](err); tc.flagsErr != 0 {
					require.True(t, ok, "a flags error exits 2")
					assert.Equal(t, tc.flagsErr, fe.Type)
				}
				assert.Zero(t, cfg.Revision, "nothing changes")
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tc.want, cfg.Protection)
			assert.Equal(t, tc.changed, cfg.Revision > 0, "a change bumps the revision, the same setting does not")
			var got hoststate.Evaluation
			require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got))
			assert.Equal(t, tc.want.NetworkRule(), got.Network)
			assert.Equal(t, tc.want.Off, got.State == hoststate.ProtectionOff)
			wantWarn := fmt.Sprintf("within %d minutes", int(host.RuntimePoll.Minutes()))
			assert.Equal(t, tc.blocked, strings.Contains(stderr(c), wantWarn), "a marker the host cannot see is reported")
		})
	}
}

func TestHostProtectionReadCommand(t *testing.T) {
	c, env := hostCommon(t, nil)
	c.JSON = true
	for _, d := range []string{".ssh", ".cargo", "tools/bin"} {
		require.NoError(t, os.MkdirAll(filepath.Join(env.home, d), 0o700))
	}
	cargo, tools := filepath.Join(env.home, ".cargo"), filepath.Join(env.home, "tools")
	require.NoError(t, os.WriteFile(filepath.Join(tools, "bin", "lint"), nil, 0o700))
	t.Setenv("PATH", filepath.Join(tools, "bin"))
	sep := string(filepath.Separator)

	add := func(path string) error {
		c.Stdout, c.Stderr = &bytes.Buffer{}, &bytes.Buffer{}
		return runCmd(c, &HostProtectionReadAddCommand{Args: HostProtectionReadArgs{Path: path}})
	}
	const noProgram = " holds no program agents run. Every agent on this computer, including agents working on tasks " +
		"from people you share desks with, can now read the files in it"
	read := func() []string {
		cfg, err := env.dir.LoadConfig()
		require.NoError(t, err)
		return cfg.Protection.Read
	}

	var refused *sandbox.RefusedError
	require.ErrorAs(t, add("~"+sep+".ssh"), &refused)
	assert.Equal(t, sandbox.ReasonCredentials, refused.Reason)
	require.ErrorAs(t, add("~"), &refused)
	assert.Equal(t, sandbox.ReasonWide, refused.Reason)
	assert.Empty(t, read())

	require.NoError(t, add("~"+sep+".cargo"))
	assert.Contains(t, stderr(c), "Agents on this computer can now read "+displayPath(cargo)+", read-only. Files named "+
		"like credentials (.npmrc, .netrc, …) stay hidden. New agent runs get it when they start. A running agent gets it with "+
		"your next message to it.")
	assert.Contains(t, stderr(c), displayPath(cargo)+noProgram, "a folder with no agent program is a warning")
	require.NoError(t, add(cargo))
	assert.Empty(t, stderr(c), "an unchanged list says nothing")
	assert.Equal(t, []string{cargo}, read(), "added once, as the resolved path")
	var got hoststate.Evaluation
	require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got))
	assert.Equal(t, []string{cargo}, got.Read)

	require.NoError(t, add(tools))
	assert.Contains(t, stderr(c), "can now read "+displayPath(tools))
	if runtime.GOOS != "windows" {
		assert.NotContains(t, stderr(c), noProgram, "a folder with a program on the agents' PATH is no warning")
	}
	require.NoError(t, runCmd(c, &HostProtectionReadRemoveCommand{Args: HostProtectionReadArgs{Path: tools}}))

	c.Stdout = &bytes.Buffer{}
	require.NoError(t, runCmd(c, &HostProtectionReadRemoveCommand{Args: HostProtectionReadArgs{Path: "~" + sep + ".cargo"}}))
	assert.Empty(t, read())
	require.EqualError(t, runCmd(c, &HostProtectionReadRemoveCommand{Args: HostProtectionReadArgs{Path: cargo}}),
		cargo+" is not on the read list")
}
