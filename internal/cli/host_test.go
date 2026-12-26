package cli

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/forge"
	"github.com/desklet-io/desklet/internal/gitops"
	"github.com/desklet-io/desklet/internal/host"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
	"github.com/desklet-io/desklet/internal/service"
)

type hostEnv struct {
	dir  *hoststate.Dir
	home string
}

func hostCommon(t *testing.T, srv *fakedesklet.Server) (Common, hostEnv) {
	t.Helper()
	dir, err := hoststate.Open(t.TempDir())
	require.NoError(t, err)
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	c := Common{
		Ctx: t.Context(), Stdin: strings.NewReader(""), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{},
		Version: "test", ConfigDir: t.TempDir(), HostDir: dir.Root(),
		seams: seams{
			pollWait:    func(context.Context, time.Duration) error { return nil },
			specs:       []runtimes.Spec{},
			folderRules: func() folders.Rules { return folders.Rules{Home: home} },
			reportWait:  300 * time.Millisecond,
			service:     fakeServices(home, ""),
			logPoll:     5 * time.Millisecond,
			protection:  evaluates(host.Evaluation{State: hoststate.ProtectionUnavailable, Reason: "No sandbox here."}),
			checkStart:  func(context.Context, runtimes.Detected) error { return nil },
			forge:       readyForge{},
			gitFacts:    knownGit(readyGit),
		},
	}
	if srv != nil {
		c.Server = srv.URL()
	}
	return c, hostEnv{dir: dir, home: home}
}

type stubEvaluator struct {
	dir *hoststate.Dir
	ev  host.Evaluation
}

func (s stubEvaluator) Evaluate(context.Context) host.Evaluation {
	cfg, _ := s.dir.LoadConfig()
	e := s.ev
	e.Settings = cfg.Protection
	if cfg.Protection.Off {
		e.State, e.Mechanism, e.Reason = hoststate.ProtectionOff, "none", "Protection is off on this computer."
	}
	return e
}

func evaluates(ev host.Evaluation) func(*hoststate.Dir) host.Evaluator {
	return func(dir *hoststate.Dir) host.Evaluator { return stubEvaluator{dir: dir, ev: ev} }
}

type serviceRunner map[string]string

func (r serviceRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	return []byte(r[strings.Join(append([]string{name}, args...), " ")]), nil
}

func fakeServices(home, enabled string) func() (*service.Service, error) {
	return func() (*service.Service, error) {
		return service.New(service.Opts{
			Runner: serviceRunner{"systemctl --user is-enabled desklet-host.service": enabled},
			GOOS:   "linux", Home: home, ConfigHome: home,
		})
	}
}

func connectHost(t *testing.T, srv *fakedesklet.Server, dir *hoststate.Dir) {
	t.Helper()
	access, refresh := srv.IssueHostTokens()
	require.NoError(t, dir.Store().Save(credentials.Credentials{
		Server: srv.URL(), AccessToken: access, RefreshToken: refresh, ExpiresAt: time.Now().Add(time.Hour),
	}))
}

// runningHostSaves plays the running host: it saves the status once ready answers, and saves again when that fails
func runningHostSaves(t *testing.T, c *Common, dir *hoststate.Dir, ready func() (hoststate.Status, bool)) {
	t.Helper()
	c.seams.reportWait = time.Minute
	go func() {
		for t.Context().Err() == nil {
			if st, ok := ready(); ok && dir.SaveStatus(st) == nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
}

func holdHostLock(t *testing.T, dir *hoststate.Dir) {
	t.Helper()
	unlock, err := dir.Lock()
	require.NoError(t, err)
	t.Cleanup(unlock)
}

func TestCommon_checkHostServer(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})

	tests := []struct {
		name    string
		server  string
		connect bool
		err     string
	}{
		{name: "no flag", connect: true},
		{name: "the same server", server: srv.URL() + "/", connect: true},
		{name: "another server", server: "https://other.example", connect: true,
			err: "this computer is connected to " + srv.URL() + ", not https://other.example"},
		{name: "not connected", server: "https://other.example"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, env := hostCommon(t, nil)
			c.Server = tc.server
			if tc.connect {
				connectHost(t, srv, env.dir)
			}

			err := runCmd(c, &HostFolderListCommand{})
			if tc.err == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.err)
			assert.Empty(t, stdout(c))
		})
	}
}

func TestRenderError_hostAuth(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "not connected", err: hostErr(credentials.ErrNotLoggedIn),
			want: "error: this computer is not connected to Desklet\nhint: run `desklet host connect`\n"},
		{name: "login required", err: hostErr(credentials.ErrLoginRequired),
			want: "error: this computer's connection was removed or expired\nhint: run `desklet host connect`\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			renderError(printer{out: &out, err: &out}, tc.err)
			assert.Equal(t, tc.want, out.String())
		})
	}
}

var readyGit = gitView{Version: "2.47.1", GH: forge.StateReady, SignIn: gitops.SignIn{Agent: gitops.AgentReady},
	NoLFS: []string{}}

func knownGit(v gitView) func(context.Context, []hoststate.Folder) gitView {
	return func(context.Context, []hoststate.Folder) gitView { return v }
}

type readyForge struct{}

func (readyForge) Status(context.Context) forge.State { return forge.StateReady }

func (readyForge) Find(context.Context, string, string, string) (*forge.PR, error) { return nil, nil }

func (readyForge) Open(context.Context, string, forge.Spec) (*forge.PR, error) {
	return nil, forge.ErrMissing
}

func (readyForge) View(context.Context, string, int) (*forge.PRView, error) {
	return nil, forge.ErrMissing
}

func (readyForge) FailedLog(context.Context, string, int64) (string, error) {
	return "", forge.ErrMissing
}
