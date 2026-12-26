package host

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/folders/gittest"
	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
	"github.com/desklet-io/desklet/internal/sandbox"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "host" {
		switch os.Args[2] {
		case "sandbox-init":
			os.Exit(testBridge(os.Args[3:]))
		case "sandbox-probe":
			var actions []sandbox.ProbeAction
			if len(os.Args) != 4 || json.Unmarshal([]byte(os.Args[3]), &actions) != nil {
				os.Exit(2)
			}
			if sandbox.RunProbe(context.Background(), actions, os.Stdout) != nil {
				os.Exit(1)
			}
			os.Exit(0)
		}
	}
	gittest.Main(m)
}

func testBridge(args []string) int {
	code, _ := sandbox.RunInit(context.Background(), args, os.Stdin, os.Stdout, os.Stderr)
	return code
}

type evalFunc func(context.Context) Evaluation

func (f evalFunc) Evaluate(ctx context.Context) Evaluation { return f(ctx) }

func unprotected(context.Context) Evaluation {
	return Evaluation{State: hoststate.ProtectionUnavailable, Mechanism: protectionNone, Reason: "no sandbox in tests"}
}

func TestProtection_Evaluate(t *testing.T) {
	t.Parallel()

	exe, err := os.Executable()
	require.NoError(t, err)
	noWrap := func(*exec.Cmd, sandbox.Policy) error { return nil }
	available := func(context.Context) error { return nil }

	tests := []struct {
		name      string
		off       bool
		available func(context.Context) error
		wrap      func(*exec.Cmd, sandbox.Policy) error
		state     string
		reason    string
	}{
		{name: "off", off: true, available: available, wrap: noWrap, state: hoststate.ProtectionOff,
			reason: textProtectionOff},
		{name: "unavailable sandbox", available: func(context.Context) error {
			return &sandbox.UnavailableError{Reason: "bubblewrap is not installed", Fix: sandbox.FixInstallBwrap}
		}, wrap: noWrap, state: hoststate.ProtectionUnavailable, reason: "bubblewrap is not installed; install bubblewrap"},
		{name: "a probe that escapes", available: available, wrap: noWrap, state: hoststate.ProtectionUnavailable,
			reason: "The self-test failed: reading a file outside the folder was not blocked"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := hoststate.Open(t.TempDir())
			require.NoError(t, err)
			_, err = dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
				c.Protection.Off = tc.off
				return nil
			})
			require.NoError(t, err)

			p := NewProtection(ProtectionOpts{Dir: dir, Exe: exe, GOOS: "darwin", Available: tc.available, Wrap: tc.wrap})
			e := p.Evaluate(t.Context())
			assert.Equal(t, tc.state, e.State)
			assert.Equal(t, protectionNone, e.mechanism())
			assert.Contains(t, e.Reason, tc.reason)
		})
	}
}

func TestProtection_EvaluateSandbox(t *testing.T) {
	t.Parallel()

	if err := sandbox.Available(t.Context()); err != nil {
		if os.Getenv("DESKLET_REQUIRE_SANDBOX") == "1" {
			t.Fatalf("the sandbox is required here: %v", err)
		}
		t.Skipf("the sandbox is unavailable here: %v", err)
	}
	exe, err := os.Executable()
	require.NoError(t, err)
	dir, err := hoststate.Open(t.TempDir())
	require.NoError(t, err)

	e := NewProtection(ProtectionOpts{Dir: dir, Exe: exe}).Evaluate(t.Context())
	require.Equal(t, hoststate.ProtectionOn, e.State, e.Reason)
	assert.Equal(t, mechanismFor(runtime.GOOS), e.Mechanism)

	entries, err := os.ReadDir(dir.Root() + "/tmp")
	require.NoError(t, err)
	assert.Empty(t, entries, "the probe folder is removed")
}

func TestProtection_CheckProgram(t *testing.T) {
	if err := sandbox.Available(t.Context()); err != nil {
		if os.Getenv("DESKLET_REQUIRE_SANDBOX") == "1" {
			t.Fatalf("the sandbox is required here: %v", err)
		}
		t.Skipf("the sandbox is unavailable here: %v", err)
	}
	exe, err := os.Executable()
	require.NoError(t, err)
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	write := func(rel, text string) string {
		path := filepath.Join(home, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(text), 0o755))
		return path
	}

	native := write("store/native/node_modules/native/version", "1.2.3\n")
	program := "#!/bin/sh\ncat " + native + " || { printf 'Error: no native\\033[31m program\\n' >&2; echo later >&2; exit 1; }\n"
	target := write("store/codex/node_modules/codex/codex.js", program)
	require.NoError(t, os.Symlink(filepath.Dir(native), filepath.Join(home, "store", "codex", "node_modules", "native")))
	write("pnpm/codex", "#!/bin/sh\nexec "+target+"\n# cmd-shim-target="+target+"\n")
	write("other/codex", program)

	tests := []struct {
		name string
		path string
		want string
	}{
		{name: "a pnpm script starts with the packages it needs", path: "pnpm"},
		{name: "a program that reads outside its own folder", path: "other", want: "exit status 1: Error: no native[31m program"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, err := hoststate.Open(t.TempDir())
			require.NoError(t, err)
			i := slices.IndexFunc(runtimes.Builtin(), func(s runtimes.Spec) bool { return s.ID == "codex" })
			env := []string{"PATH=" + filepath.Join(home, tt.path) + ":/usr/bin:/bin"}
			d := runtimes.Detect(t.Context(), runtimes.Builtin()[i:i+1], dir, env)[0]
			require.Equal(t, "1.2.3", d.Version, "it starts without protection")

			err = NewProtection(ProtectionOpts{Dir: dir, Exe: exe}).CheckProgram(t.Context(), d, nil)

			if tt.want == "" {
				require.NoError(t, err)
			} else {
				require.EqualError(t, err, tt.want)
			}
			entries, err := os.ReadDir(filepath.Join(dir.Root(), "tmp"))
			require.NoError(t, err)
			assert.Empty(t, entries, "the check folder is removed")
		})
	}
}

func TestEvaluation_runtimes(t *testing.T) {
	t.Parallel()

	sandboxed := runtimes.Spec{ID: "claude-code", Name: "Claude Code", Vendor: &gateway.Vendor{},
		KeyEnv: map[gateway.KeyKind]string{gateway.KeyAPI: "ANTHROPIC_API_KEY"},
		Home:   runtimes.Home{Owned: func(_, _ string, _ runtimes.Prefs) map[string][]byte { return nil }}}
	plain := runtimes.Spec{ID: "other", Name: "Other"}
	on := Evaluation{State: hoststate.ProtectionOn, Mechanism: "seatbelt"}
	off := Evaluation{State: hoststate.ProtectionOff, Mechanism: protectionNone, Reason: textProtectionOff}
	detected := func(s runtimes.Spec, signedIn bool, key gateway.KeyKind) runtimes.Detected {
		return runtimes.Detected{Spec: s, Version: "1.0", Launch: []string{"x"}, SignedIn: signedIn, Key: key}
	}

	tests := []struct {
		name       string
		eval       Evaluation
		d          runtimes.Detected
		protection string
		signedIn   bool
		reason     string
	}{
		{name: "protected with a key", eval: on, d: detected(sandboxed, false, gateway.KeyAPI),
			protection: "seatbelt", signedIn: true},
		{name: "protected without a key", eval: on, d: detected(sandboxed, true, ""), protection: "seatbelt"},
		{name: "no sandbox rules", eval: on, d: detected(plain, true, ""), protection: protectionNone, signedIn: true,
			reason: "Desklet has no sandbox rules for Other."},
		{name: "protection off", eval: off, d: detected(sandboxed, true, gateway.KeyAPI), protection: protectionNone,
			signedIn: true, reason: textProtectionOff},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rts := []runtimes.Detected{tc.d}
			report := runtimeReport(rts, tc.eval, false)
			require.Len(t, report, 1)
			assert.Equal(t, tc.protection, report[0].Protection)
			assert.Equal(t, tc.signedIn, report[0].SignedIn)

			st := tc.eval.Status(rts)
			require.Len(t, st.Runtimes, 1)
			assert.Equal(t, tc.protection != protectionNone, st.Runtimes[0].Protected)
			assert.Equal(t, tc.reason, st.Runtimes[0].Reason)
		})
	}
}

func TestHost_protectionReport(t *testing.T) {
	t.Parallel()

	hh := newHostHarness(t)
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	hh.protect = evalFunc(func(context.Context) Evaluation {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		cfg, err := hh.dir.LoadConfig()
		if err != nil || cfg.Protection.Off {
			return Evaluation{State: hoststate.ProtectionOff, Mechanism: protectionNone, Settings: cfg.Protection}
		}
		return Evaluation{State: hoststate.ProtectionOn, Mechanism: "seatbelt", Settings: cfg.Protection}
	})
	hh.run(t)

	<-started
	assert.Nil(t, hh.srv.HostState(), "the first report waits for the evaluation")
	close(release)
	hh.waitReported(t)
	st := hh.srv.HostState()
	assert.Equal(t, "seatbelt", st.Protection)
	assert.Equal(t, "model", st.Network)
	assert.Equal(t, protectionNone, st.Runtimes[0].Protection, "the fake runtime has no sandbox rules")

	_, err := hh.dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
		c.Protection.Off = true
		return nil
	})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return hh.srv.HostState().Protection == protectionNone }, runWait, poll,
		"turning protection off is re-reported")
	assert.Equal(t, int32(2), calls.Load())

	require.Eventually(t, func() bool {
		s, err := hh.dir.LoadStatus()
		return err == nil && s.Protection != nil && s.Protection.State == hoststate.ProtectionOff
	}, runWait, poll)
}

func TestHost_fullAccessReport(t *testing.T) {
	t.Parallel()

	hh := newHostHarness(t)
	hh.spec.Vendor = &gateway.Vendor{}
	hh.spec.Home = runtimes.Home{Owned: func(_, _ string, _ runtimes.Prefs) map[string][]byte { return nil }}
	hh.poll = poll
	var evaluated, detected atomic.Int32
	hh.spec.SignedIn = func(context.Context, runtimes.Run, string) bool {
		detected.Add(1)
		return true
	}
	hh.protect = evalFunc(func(context.Context) Evaluation {
		evaluated.Add(1)
		return Evaluation{State: hoststate.ProtectionOn, Mechanism: "seatbelt"}
	})
	hh.run(t)
	hh.waitReported(t)

	allow := func(at *time.Time) {
		_, err := hh.dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
			c.FullAccessAllowedAt = at
			return nil
		})
		require.NoError(t, err)
	}
	reported := func() *fakedesklet.HostFullAccess { return hh.srv.HostState().Runtimes[0].FullAccess }
	require.NotNil(t, reported())
	assert.False(t, reported().Allowed)

	now := time.Now()
	allow(&now)
	require.Eventually(t, func() bool { return reported().Allowed && len(reported().Models) == 2 }, runWait, poll,
		"a yes is reported with the program's own models")

	polled := detected.Load()
	require.Eventually(t, func() bool { return detected.Load() >= polled+3 }, runWait, poll)
	allow(nil)
	require.Eventually(t, func() bool { return !reported().Allowed && len(reported().Models) == 0 }, runWait, poll,
		"a yes taken back is reported")

	assert.Equal(t, int32(1), evaluated.Load(), "neither an unchanged poll nor the yes repeats the self-test")
}
