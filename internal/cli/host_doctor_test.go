package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/forge"
	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/gitops"
	"github.com/desklet-io/desklet/internal/host"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
	"github.com/desklet-io/desklet/internal/sandbox"
)

func TestHostDoctorCommand_Execute(t *testing.T) {
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	on := host.Evaluation{State: hoststate.ProtectionOn, Mechanism: "seatbelt"}
	unavailable := func(err *sandbox.UnavailableError) host.Evaluation {
		return host.Evaluation{State: hoststate.ProtectionUnavailable, Mechanism: "none", Reason: err.Error()}
	}

	tests := []struct {
		name     string
		ev       host.Evaluation
		noKey    bool
		startErr error
		chatgpt  bool
		off      bool
		path     []string
		service  []string
		programs []string
		fail     bool
		out      []string
		problems int
		hidden   []hiddenView
		update   *hoststate.Update
		git      *gitView
		repo     bool
	}{
		{name: "all good", ev: on, path: []string{"/usr/bin"}, repo: true,
			out: []string{"Protection     on: Seatbelt, self-test passed\n", "with the key stored here\n",
				"Agents may reach  nothing else (network rule: model only)\n",
				"Git            2.47.1, GitHub CLI signed in, an ssh agent with keys, no credential helper\n",
				"Problems       none\n"}},
		{name: "update required", ev: on, fail: true, problems: 1,
			update: &hoststate.Update{Version: "test", Minimum: "0.4.0"},
			out: []string{"Update required: this computer runs desklet test; Desklet needs 0.4.0 or newer; " +
				"update desklet the way you installed it\n"}},
		{name: "an update record of another version", ev: on, update: &hoststate.Update{Version: "0.3.0"},
			out: []string{"Problems       none\n"}},
		{name: "bwrap missing", fail: true, problems: 1,
			ev: unavailable(&sandbox.UnavailableError{Reason: "bubblewrap is not installed", Fix: sandbox.FixInstallBwrap}),
			out: []string{"sudo apt install bubblewrap", "Agents may reach  anything: agents run without protection\n",
				"`desklet host allow-unprotected`: agents then take tasks only from you"}},
		{name: "protection off and unprotected allowed", ev: on, off: true,
			out: []string{"Protection     off: agents take tasks only from you\n", "Problems       none\n"}},
		{name: "a protected runtime with no key", ev: on, noKey: true, problems: 1,
			out: []string{"protected, no key: desklet host login fakert --key", "once a key is stored here",
				"Fake runtime has no key stored here; run `desklet host login fakert --key`"}},
		{name: "a program that does not start under protection", ev: on, startErr: errors.New("exit status 1: Error: no access"),
			problems: 1, out: []string{"Fake runtime does not start under protection: exit status 1: Error: no access"}},
		{name: "a protected program on a ChatGPT plan needs no key", ev: on, noKey: true, chatgpt: true,
			out: []string{"chat.example.com        Fake runtime's model calls on a ChatGPT plan, with the sign-in stored here\n",
				"auth.example.com        renewing Fake runtime's ChatGPT sign-in\n", "protected, ChatGPT plan signed in\n",
				"Problems       none\n"}},
		{name: "hidden folders grouped, with a shim", ev: on,
			path: []string{".local/share/mise/installs/bun/latest/bin", ".local/share/mise/installs/go/1.25.3/bin",
				".local/share/mise/shims", ".cargo/bin", "/usr/bin"},
			programs: []string{".local/share/mise/installs/bun/latest/bin/bun",
				".local/share/mise/installs/go/1.25.3/bin/go", ".local/share/mise/installs/go/1.25.3/bin/gofmt",
				".local/share/mise/shims/bun"},
			hidden: []hiddenView{
				{Add: ".local/share/mise/installs", Entries: []string{".local/share/mise/installs/bun/latest/bin",
					".local/share/mise/installs/go/1.25.3/bin"}, Programs: []string{"bun", "go", "gofmt"}},
				{Entries: []string{".local/share/mise/shims"}, Programs: []string{"bun"}, Shim: true},
			},
			out: []string{"Hidden         Programs agents can't run, on this terminal's PATH (`read add` lets every agent " +
				"read the folder, read-only)\n" +
				"  - {home}/.local/share/mise/installs (bun, go, gofmt): desklet host --host-dir {dir} protection read " +
				"add {home}/.local/share/mise/installs\n" +
				"  - {home}/.local/share/mise/shims (bun): works only from your own terminal\n"}},
		{name: "the service's PATH without the folders agents change", ev: on, repo: true,
			path: []string{"go/bin"}, service: []string{"site/bin", "tools/bin", "/usr/bin"},
			hidden: []hiddenView{{Add: "tools/bin", Entries: []string{"tools/bin"}, Programs: []string{}}},
			out:    []string{"Programs agents can't run, on the service's PATH"}},
		{name: "an old git", ev: on, problems: 1, git: &gitView{Version: "2.39.5", GH: forge.StateReady,
			SignIn: gitops.SignIn{Agent: gitops.AgentReady}},
			out: []string{"git 2.39.5 is older than 2.43; update git to run agents in git folders"}},
		{name: "no gh, no push sign-in and LFS without git-lfs", ev: on, repo: true, problems: 3,
			git: &gitView{Version: "2.47.1", GH: forge.StateMissing, SignIn: gitops.SignIn{Agent: gitops.AgentMissing},
				NoLFS: []string{"site"}},
			out: []string{"GitHub CLI (gh) is not installed; install it and run `gh auth login`",
				"the service sees no ssh agent and no credential helper, so pushes cannot sign in; add your key with `ssh-add`",
				"site uses Git LFS and git-lfs is not installed; install git-lfs"}},
		{name: "a credential helper signs pushes in without an agent", ev: on, repo: true, problems: 1,
			git: &gitView{Version: "2.47.1", GH: forge.StateSignedOut, SignIn: gitops.SignIn{Agent: gitops.AgentNoKeys,
				Helper: true}},
			out: []string{"GitHub CLI signed out, an ssh agent with no keys, a credential helper\n",
				"GitHub CLI (gh) is not signed in; run `gh auth login`"}},
		{name: "without a git folder gh and the push sign-in are no problem", ev: on,
			git: &gitView{Version: "2.47.1", GH: forge.StateMissing, SignIn: gitops.SignIn{Agent: gitops.AgentMissing}},
			out: []string{"Git            2.47.1, no GitHub CLI, no ssh agent, no credential helper\n", "Problems       none\n"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.programs) > 0 && runtime.GOOS == "windows" {
				t.Skip("no executable bit on windows")
			}
			c, env := hostCommon(t, nil)
			spec := protectedRuntime(t, "https://api.example.com")
			if tc.chatgpt {
				spec.ChatGPT = signInChatGPT(t, env.dir, spec.ID)
			}
			c.seams.specs, c.seams.protection = []runtimes.Spec{spec}, evaluates(tc.ev)
			c.seams.checkStart = func(context.Context, runtimes.Detected) error { return tc.startErr }
			if tc.git != nil {
				c.seams.gitFacts = knownGit(*tc.git)
			}
			connectHost(t, srv, env.dir)
			require.NoError(t, env.dir.SaveStatus(hoststate.Status{UpdateRequired: tc.update}))
			if !tc.noKey {
				require.NoError(t, spec.SaveKey(env.dir, gateway.KeyAPI, "fk-secret"))
			}

			cargo := filepath.Join(env.home, ".cargo")
			allowed := time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)
			_, err := env.dir.UpdateConfig(t.Context(), func(cfg *hoststate.Config) error {
				cfg.Name, cfg.Protection.Off, cfg.Protection.Read = "studio", tc.off, []string{cargo}
				cfg.UnprotectedAllowedAt = &allowed
				if tc.repo {
					cfg.Folders = []hoststate.Folder{{Path: filepath.Join(env.home, "site"), Label: "site", Git: true}}
				}
				return nil
			})
			require.NoError(t, err)

			pathEnv := func(entries []string) string {
				path := make([]string, 0, len(entries))
				for _, p := range entries {
					if !strings.HasPrefix(p, "/") {
						p = filepath.Join(env.home, p)
						require.NoError(t, os.MkdirAll(p, 0o700))
					}
					path = append(path, p)
				}
				return strings.Join(path, string(filepath.ListSeparator))
			}
			t.Setenv("PATH", pathEnv(tc.path))
			if tc.service != nil {
				require.NoError(t, env.dir.SaveService(hoststate.Service{Path: pathEnv(tc.service)}))
			}
			for _, p := range tc.programs {
				require.NoError(t, os.WriteFile(filepath.Join(env.home, p), nil, 0o700))
			}
			placeholders := strings.NewReplacer("{home}", displayPath(env.home), "{dir}", env.dir.CustomRoot())

			err = runCmd(c, &HostDoctorCommand{})
			if tc.fail {
				require.ErrorIs(t, err, errSilentExit, "unavailable protection and an old desklet exit 1")
			} else {
				require.NoError(t, err)
			}
			out := stdout(c)
			assert.True(t, strings.HasPrefix(out, "Desklet on studio\n\nTalks to\n  "+srv.URL()), out)
			assert.Contains(t, out, "api.example.com")
			assert.NotContains(t, out, "fk-secret")
			for _, want := range tc.out {
				assert.Contains(t, out, placeholders.Replace(want))
			}

			c.Stdout, c.JSON = &bytes.Buffer{}, true
			err = runCmd(c, &HostDoctorCommand{})
			assert.Equal(t, tc.fail, err != nil)
			var got doctorView
			require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got))
			assert.NotContains(t, stdout(c), "fk-secret")
			assert.Len(t, got.Problems, tc.problems)
			assert.Equal(t, []string{cargo}, got.Protection.Read)
			want := []hiddenView{}
			for _, h := range tc.hidden {
				if h.Add != "" {
					h.Add = filepath.Join(env.home, h.Add)
				}
				for i, e := range h.Entries {
					h.Entries[i] = filepath.Join(env.home, e)
				}
				want = append(want, h)
			}
			assert.Equal(t, want, got.Hidden)
		})
	}
}
