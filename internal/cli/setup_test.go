package cli

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/host"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
	"github.com/desklet-io/desklet/internal/sandbox"
	"github.com/desklet-io/desklet/internal/service"
)

type loginService struct {
	enabled  bool
	down     bool
	restarts int
}

func (s *loginService) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	switch args[1] {
	case "show":
		if s.down {
			return nil, errors.New("exit status 1")
		}
	case "enable":
		s.enabled = true
	case "restart":
		s.restarts++
	case "is-enabled":
		if s.enabled {
			return []byte("enabled"), nil
		}
	}
	return nil, nil
}

func setupCommon(t *testing.T, srv *fakedesklet.Server, specs ...runtimes.Spec) (Common, hostEnv, *loginService) {
	t.Helper()
	c, env := hostCommon(t, srv)
	login := &loginService{}
	c.seams.specs = specs
	c.seams.terminal = func() bool { return true }
	c.seams.openURL = func(string) error { return nil }
	c.seams.protection = evaluates(host.Evaluation{State: hoststate.ProtectionOn, Mechanism: "seatbelt"})
	c.seams.service = func() (*service.Service, error) {
		return service.New(service.Opts{Runner: login, GOOS: "linux", Home: env.home, ConfigHome: env.home})
	}
	return c, env, login
}

type onRead struct {
	do    func()
	input *strings.Reader
}

func (r *onRead) Read(p []byte) (int, error) {
	if r.do != nil {
		r.do()
		r.do = nil
	}
	return r.input.Read(p)
}

func TestSetupCommand_Execute(t *testing.T) {
	t.Parallel()

	type fixture struct {
		c     *Common
		env   hostEnv
		srv   *fakedesklet.Server
		login *loginService
		spec  *runtimes.Spec
	}
	setUp := func(t *testing.T, f fixture) {
		c := *f.c
		c.Stdout, c.Stderr = &strings.Builder{}, &strings.Builder{}
		require.NoError(t, runCmd(c, &SetupCommand{Args: SetupArgs{Program: "fakert"}}))
		require.NoError(t, f.env.dir.SaveStatus(hoststate.Status{Version: "test", State: hoststate.StateRunning,
			MaxRuns: 5, KeepAwake: true}))
	}
	running := func(t *testing.T, f fixture, change func(*hoststate.Status)) {
		setUp(t, f)
		holdHostLock(t, f.env.dir)
		st, err := f.env.dir.LoadStatus()
		require.NoError(t, err)
		change(&st)
		require.NoError(t, f.env.dir.SaveStatus(st))
	}

	tests := []struct {
		name      string
		prepare   func(t *testing.T, f fixture)
		err       string
		connected bool
		restarts  int
		want      []string
		absent    []string
	}{
		{name: "a fresh computer", connected: true, restarts: 1,
			want: []string{"Type this code on the page that opens", "Connected this computer to", "Desklet now runs on this computer",
				"login args:", "Fake runtime is ready."}},
		{name: "a second run repeats nothing", connected: true, restarts: 1,
			prepare: func(t *testing.T, f fixture) {
				setUp(t, f)
				holdHostLock(t, f.env.dir)
			},
			want:   []string{"already connected", "Desklet already runs on this computer.", "Fake runtime is ready."},
			absent: []string{"Type this code", "login args:"}},
		{name: "a changed PATH reinstalls the service", connected: true, restarts: 2,
			prepare: func(t *testing.T, f fixture) {
				setUp(t, f)
				holdHostLock(t, f.env.dir)
				saved, err := f.env.dir.LoadService()
				require.NoError(t, err)
				saved.Path = "/old/bin"
				require.NoError(t, f.env.dir.SaveService(saved))
			},
			want: []string{"already connected", "Desklet now runs on this computer"}, absent: []string{"login args:"}},
		{name: "an older running host is replaced", connected: true, restarts: 2,
			prepare: func(t *testing.T, f fixture) {
				setUp(t, f)
				holdHostLock(t, f.env.dir)
				require.NoError(t, f.env.dir.SaveStatus(hoststate.Status{Version: "older", MaxRuns: 5, KeepAwake: true}))
			},
			want: []string{"Desklet now runs on this computer"}, absent: []string{"Type this code"}},
		{name: "a missing program, then found", connected: true, restarts: 1,
			prepare: func(t *testing.T, f fixture) {
				hidden := f.spec.Program + ".away"
				require.NoError(t, os.Rename(f.spec.Program, hidden))
				f.c.Stdin = &onRead{input: strings.NewReader("\n"), do: func() {
					assert.NoError(t, os.Rename(hidden, f.spec.Program))
				}}
			},
			want: []string{"Fake runtime is not installed. Get Fake runtime here: https://fake.example/install",
				"Fake runtime is ready."}},
		{name: "a signed-out computer connects again", connected: true, restarts: 2,
			prepare: func(t *testing.T, f fixture) {
				setUp(t, f)
				f.srv.DisconnectHost()
			},
			want: []string{"Type this code", "Connected this computer to"}, absent: []string{"login args:"}},
		{name: "a running host that has to connect again", connected: true, restarts: 1,
			prepare: func(t *testing.T, f fixture) {
				running(t, f, func(st *hoststate.Status) { st.State = hoststate.StateConnectAgain })
			},
			want: []string{"Type this code", "Connected this computer to"}},
		{name: "another computer signed in as this one", connected: true, restarts: 1, err: "`desklet host reset-identity`",
			prepare: func(t *testing.T, f fixture) {
				running(t, f, func(st *hoststate.Status) { st.State = hoststate.StateReplaced })
			}},
		{name: "a server that does not answer starts no new connection", connected: true, restarts: 1,
			err: "check this computer's connection",
			prepare: func(t *testing.T, f fixture) {
				setUp(t, f)
				f.srv.FailNext(http.MethodPut, "/api/host/v1/state", http.StatusInternalServerError, "{}", nil)
			},
			absent: []string{"Type this code"}},
		{name: "another server is not the connected one", connected: true, restarts: 1, err: "127.0.0.1:1",
			prepare: func(t *testing.T, f fixture) {
				setUp(t, f)
				f.c.Server = "http://127.0.0.1:1"
			},
			absent: []string{"already connected"}},
		{name: "a desklet the server refuses", connected: true, restarts: 1, err: "install.sh | sh",
			prepare: func(t *testing.T, f fixture) {
				setUp(t, f)
				f.srv.SetHostMinVersion("9.0.0")
			}},
		{name: "working agents are not stopped without a yes", connected: true, restarts: 1, err: "agents keep working",
			prepare: func(t *testing.T, f fixture) {
				running(t, f, func(st *hoststate.Status) { st.Version, st.Runs = "older", []hoststate.StatusRun{{Run: "run_1"}} })
				f.c.Stdin = strings.NewReader("stop\n")
			},
			want: []string{"stops the work agents do now (1 running)"}},
		{name: "no login service stops and changes nothing", err: "setup stopped: nothing was changed",
			prepare: func(_ *testing.T, f fixture) {
				f.login.down = true
				f.c.Stdin = strings.NewReader("\nstop\n")
			},
			absent: []string{"Type this code"}},
		{name: "a host that runs without a login service", connected: true, restarts: 1,
			prepare: func(t *testing.T, f fixture) {
				running(t, f, func(st *hoststate.Status) { st.Version = "older" })
				f.login.down = true
			},
			want: []string{"without a login service", "Fake runtime is ready."}},
		{name: "protection turned off uses the program's own sign-in", connected: true, restarts: 1,
			prepare: func(t *testing.T, f fixture) {
				f.c.seams.specs = []runtimes.Spec{protectedRuntime(t, "http://127.0.0.1:1")}
				f.c.seams.protection = evaluates(host.Evaluation{State: hoststate.ProtectionUnavailable, Reason: "No sandbox here."})
				_, err := f.env.dir.UpdateConfig(t.Context(), func(cfg *hoststate.Config) error {
					now := time.Now()
					cfg.UnprotectedAllowedAt = &now
					return nil
				})
				require.NoError(t, err)
			},
			want: []string{"login args:"}, absent: []string{"key (it is not shown)"}},
		{name: "unavailable protection stops and changes nothing", err: "setup stopped: nothing was changed",
			prepare: func(_ *testing.T, f fixture) {
				f.c.Stdin = strings.NewReader("\nstop\n")
				f.c.seams.protection = evaluates(host.Evaluation{State: hoststate.ProtectionUnavailable, Missing: &sandbox.UnavailableError{
					Reason: "bubblewrap is not installed", Commands: []string{"sudo apt install bubblewrap"}}})
			},
			want: []string{"bubblewrap is not installed", "\n  sudo apt install bubblewrap\n"}, absent: []string{"Type this code"}},
		{name: "no terminal", err: "`desklet host connect`, `desklet host install` and `desklet host login <program> --key`",
			prepare: func(_ *testing.T, f fixture) { f.c.seams.terminal = func() bool { return false } }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := fakeRuntime(t)
			spec.InstallPage = "https://fake.example/install"
			srv := fakedesklet.New(t, fakedesklet.Opts{})
			c, env, login := setupCommon(t, srv, spec)
			if tc.prepare != nil {
				tc.prepare(t, fixture{c: &c, env: env, srv: srv, login: login, spec: &spec})
			}
			require.NoError(t, os.RemoveAll(env.dir.RuntimesChanged()))

			err := runCmd(c, &SetupCommand{Args: SetupArgs{Program: "fakert"}})

			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				assert.Empty(t, stdout(c))
			} else {
				require.NoError(t, err)
				assert.Equal(t, "\nDone. Go back to Desklet in your browser.\n", stdout(c))
				assert.FileExists(t, env.dir.RuntimesChanged(), "the running host looks at the program again")
			}
			_, err = env.dir.Store().Load()
			assert.Equal(t, tc.connected, err == nil)
			assert.Equal(t, tc.connected, login.enabled)
			assert.Equal(t, tc.restarts, login.restarts)
			for _, w := range tc.want {
				assert.Contains(t, stderr(c), w)
			}
			for _, w := range tc.absent {
				assert.NotContains(t, stderr(c), w)
			}

			if tc.restarts == 0 {
				return
			}
			unit, err := os.ReadFile(filepath.Join(env.home, "systemd", "user", "desklet-host.service"))
			require.NoError(t, err)
			if tc.restarts > 1 {
				assert.Contains(t, string(unit), "--max-runs 5 --keep-awake", "a new install keeps the person's own settings")
			} else {
				assert.Equal(t, runtime.GOOS == "darwin", strings.Contains(string(unit), "--keep-awake"),
					"a Mac must not fall asleep in the middle of a task")
			}
		})
	}
}

func TestSetupCommand_wsl(t *testing.T) {
	t.Setenv("WSL_DISTRO_NAME", "Ubuntu")
	c, _, _ := setupCommon(t, fakedesklet.New(t, fakedesklet.Opts{}), fakeRuntime(t))

	require.NoError(t, runCmd(c, &SetupCommand{Args: SetupArgs{Program: "fakert"}}))

	assert.Contains(t, stderr(c), "instanceIdleTimeout=-1", "WSL stops the host when its last window closes")
	assert.NotContains(t, stderr(c), "whenever you log in")
}

func TestSetupCommand_Execute_json(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	c, _, _ := setupCommon(t, srv, fakeRuntime(t))
	c.JSON, c.Stdin = true, strings.NewReader("2\n")

	require.NoError(t, runCmd(c, &SetupCommand{}))

	assert.Contains(t, stderr(c), "  1  Fake runtime\n  2  Skip\n")
	assert.JSONEq(t, `{"schemaVersion":1,"server":"`+srv.URL()+`","connected":true,"installed":true,"signedIn":false}`, stdout(c))
}

func TestSetupCommand_Execute_fullAccessOnAnotherAccount(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	c, env, _ := setupCommon(t, srv, fakeRuntime(t))
	c.Stdin = strings.NewReader("yes\n")
	setup := &SetupCommand{Args: SetupArgs{Program: "fakert"}, FullAccess: true}
	require.NoError(t, runCmd(c, setup))
	first, err := env.dir.LoadConfig()
	require.NoError(t, err)
	require.NotNil(t, first.FullAccessAllowedAt)
	srv.DisconnectHost()
	srv.SwitchAccount()

	c.Stdin = strings.NewReader("no\n")
	require.ErrorContains(t, runCmd(c, setup), "full access is not allowed")

	cfg, err := env.dir.LoadConfig()
	require.NoError(t, err)
	assert.Nil(t, cfg.FullAccessAllowedAt, "the new account needs a yes of its own")
}
