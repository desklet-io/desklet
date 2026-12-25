package host

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/netproxy"
	"github.com/desklet-io/desklet/internal/proc"
	"github.com/desklet-io/desklet/internal/sandbox"
)

const textStartedAgain = "Started again on Mac with this computer's new settings|"

type restartRun struct {
	h      *harness
	record string

	mu       sync.Mutex
	policies []sandbox.Policy
}

func newRestartRun(t *testing.T, checked func(now hoststate.Protection) hoststate.Protection, flags ...string) *restartRun {
	t.Helper()
	rr := &restartRun{h: newHarness(t)}
	rr.record = rr.h.record(t)
	rr.h.useSandbox(t, bridgeWrap(t, func(p sandbox.Policy) {
		rr.mu.Lock()
		defer rr.mu.Unlock()
		rr.policies = append(rr.policies, p)
	}))

	rt := rr.h.protectedRuntime(t, newVendor(t).URL, true, flags...)
	rt.Spec.DefaultMode = "default"
	rt.Spec.ProtectedModes = []string{"bypassPermissions"}
	rt.Launch = append(slices.Clone(rt.Launch), "--bypass")
	rr.h.rt, rr.h.protected = &rt, true
	rr.h.opts.SettingsWait = 100 * time.Millisecond

	rr.h.opts.Evaluation = func() Evaluation {
		cfg, err := rr.h.dir.LoadConfig()
		require.NoError(t, err)
		ev := *protectedOn()
		ev.Settings = checked(cfg.Protection)
		if ev.Settings.Off {
			ev.State = hoststate.ProtectionOff
		}
		return ev
	}
	return rr
}

// on Linux the agent reaches its gateway and proxy only through the bridge sandbox.Wrap starts in its network namespace
func bridgeWrap(t *testing.T, record func(sandbox.Policy)) func(*exec.Cmd, sandbox.Policy) error {
	t.Helper()
	if runtime.GOOS != "linux" {
		return func(_ *exec.Cmd, p sandbox.Policy) error {
			record(p)
			return nil
		}
	}

	if _, sandboxed := realWrap(t); !sandboxed {
		t.Skip("the sandbox is unavailable here")
	}
	bwrap, err := exec.LookPath("bwrap")
	require.NoError(t, err)

	return func(cmd *exec.Cmd, p sandbox.Policy) error {
		record(p)
		listens := make([]sandbox.Listen, 0, 2)
		for _, ep := range []sandbox.Endpoint{p.Proxy, p.Gateway} {
			listens = append(listens, sandbox.Listen{Addr: net.JoinHostPort("127.0.0.1", strconv.Itoa(ep.Port)), Socket: ep.Socket})
		}
		argv := append([]string{cmd.Path}, cmd.Args[1:]...)
		cmd.Path = bwrap
		cmd.Args = append([]string{bwrap, "--die-with-parent", "--unshare-net", "--dev-bind", "/", "/", "--",
			p.Exe, "host", "sandbox-init"}, sandbox.BridgeArgs(listens, argv)...)
		return nil
	}
}

func (rr *restartRun) started() []sandbox.Policy {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return slices.Clone(rr.policies)
}

func (rr *restartRun) lastPrompt(t *testing.T) string {
	t.Helper()
	entries, err := os.ReadDir(rr.record)
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(rr.record, strconv.Itoa(len(entries))+".txt"))
	require.NoError(t, err)
	return string(data)
}

func lateCheck() func(hoststate.Protection) hoststate.Protection {
	var calls atomic.Int32
	return func(now hoststate.Protection) hoststate.Protection {
		if len(now.Read) > 0 && calls.Add(1) <= 2 {
			return hoststate.Protection{}
		}
		return now
	}
}

func TestRunner_restart(t *testing.T) {
	t.Parallel()

	toolchain := t.TempDir()
	resolved, err := filepath.EvalSymlinks(toolchain)
	require.NoError(t, err)

	addRead := func(p *hoststate.Protection) { p.Read = append(p.Read, toolchain) }
	current := func(now hoststate.Protection) hoststate.Protection { return now }
	tests := []struct {
		name        string
		before      func(*hoststate.Protection)
		change      func(*hoststate.Protection)
		checked     func(now hoststate.Protection) hoststate.Protection
		again       func(*hoststate.Protection)
		flags       []string
		stopAsking  bool
		plant       bool
		wantRestart bool
		wantRead    bool
		wantFresh   bool
		wantPrompt  string
	}{
		{name: "an added folder restarts the agent on the same session", change: addRead, checked: current,
			wantRestart: true, wantRead: true, wantPrompt: "You were started again and can now read " + resolved + "."},
		{name: "a new network rule restarts the agent", checked: current, wantRestart: true,
			change:     func(p *hoststate.Protection) { p.Network = netproxy.NetworkRegistries },
			wantPrompt: promptRestarted + "\n" + promptNetPackage},
		{name: "a removed folder restarts the agent without it", before: addRead, checked: current,
			change: func(p *hoststate.Protection) { p.Read = nil }, wantRestart: true,
			wantPrompt: promptRestarted + "\nYou can no longer read " + resolved + "."},
		{name: "an unchanged computer keeps the agent", change: func(*hoststate.Protection) {}, checked: current},
		{name: "turning protection off never restarts", checked: current,
			change: func(p *hoststate.Protection) { addRead(p); p.Off = true }},
		{name: "settings the self-test has not passed keep the old sandbox", change: addRead,
			checked: func(hoststate.Protection) hoststate.Protection { return hoststate.Protection{} }},
		{name: "a self-test that finishes after the message still restarts", change: addRead, checked: lateCheck(),
			wantRestart: true, wantRead: true, wantPrompt: "can now read"},
		{name: "a second change during the wait restarts with the latest checked settings", change: addRead,
			checked: current, again: func(p *hoststate.Protection) { p.Network = netproxy.NetworkRegistries },
			wantRestart: true, wantRead: true, wantPrompt: "can now read"},
		{name: "a refused reopen starts a new session with the full first prompt", change: addRead, checked: current,
			flags: []string{"--no-resume", "--no-load"}, wantRestart: true, wantRead: true, wantFresh: true,
			wantPrompt: "A task from"},
		{name: "a stop-asking switch survives the restart", change: addRead, checked: current, stopAsking: true,
			wantRestart: true, wantRead: true, wantPrompt: "can now read"},
		{name: "a redirect planted before the restart is removed, not taken as the new baseline", change: addRead,
			checked: current, plant: true, wantRestart: true, wantRead: true, wantPrompt: "can now read"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var rr *restartRun
			checked := tc.checked
			if tc.again != nil {
				var once sync.Once
				checked = func(now hoststate.Protection) hoststate.Protection {
					changed := false
					once.Do(func() {
						_, err := rr.h.dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
							tc.again(&c.Protection)
							return nil
						})
						require.NoError(t, err)
						changed = true
					})
					if changed {
						return hoststate.Protection{}
					}
					return now
				}
			}
			rr = newRestartRun(t, checked, tc.flags...)
			h := rr.h
			if tc.before != nil {
				_, err := h.dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
					tc.before(&c.Protection)
					return nil
				})
				require.NoError(t, err)
			}

			script := "#fake mcp post_message {\"kind\":\"question\"}"
			if tc.stopAsking {
				script = "#fake ask Edit a.go\n" + script
			}
			r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Work", Instruction: script},
				Agent: fakedesklet.StartAgent{Name: "Coder", Options: map[string]any{"mode": "plan"}}}, false)
			if tc.stopAsking {
				h.waitRequests(t, run, 1)
				h.srv.AnswerStopAsking(run, "p1", "allow")
				h.answers(t, run, r.answer)
			}
			waitState(t, h, run, fakedesklet.RunWaiting, 3)
			planted := filepath.Join(h.repo, ".git", "config.worktree")
			if tc.plant {
				require.NoError(t, os.WriteFile(planted, []byte("x"), 0o644))
			}

			_, err := h.dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
				tc.change(&c.Protection)
				return nil
			})
			require.NoError(t, err)
			h.srv.SendMessage(run, fakedesklet.Message{Text: "done"})
			h.deliver(t, r, run)
			var prompt string
			if tc.wantFresh {
				waitState(t, h, run, fakedesklet.RunWaiting, 5)
				prompt = rr.lastPrompt(t)
				h.srv.SendMessage(run, fakedesklet.Message{Text: "bye"})
				h.deliver(t, r, run)
			}
			waitRun(t, r)

			v := h.srv.Run(run)
			require.Equal(t, fakedesklet.RunFinished, v.State, v.Error)
			policies := rr.started()
			if prompt == "" {
				prompt = rr.lastPrompt(t)
			}
			assert.Contains(t, prompt, "done", "the person's message reaches the agent")
			if tc.plant {
				assert.NoFileExists(t, planted)
				assert.Equal(t, "The agent created git files that can redirect git: .git/config.worktree. Desklet removed them.|",
					eventTexts(t, v, "error"))
			}

			if !tc.wantRestart {
				assert.Len(t, policies, 1, "the agent keeps its process and sandbox")
				assert.Len(t, pids(t, h.repo), 1)
				assert.NotContains(t, eventTexts(t, v, "status"), textStartedAgain)
				assert.NotContains(t, prompt, "started again")
				return
			}

			require.Len(t, policies, 2, "one restart")
			assert.Equal(t, tc.before != nil, slices.Contains(policies[0].Read, resolved))
			assert.Equal(t, tc.wantRead, slices.Contains(policies[1].Read, resolved),
				"the new sandbox is built from the computer's current settings")
			assert.Equal(t, 1, strings.Count(eventTexts(t, v, "status"), textStartedAgain),
				"the work log says it started again and names no folder")
			assert.NotContains(t, eventTexts(t, v, "status"), toolchain)
			cfg, err := h.dir.LoadConfig()
			require.NoError(t, err)
			assert.Equal(t, cfg.Protection.NetworkRule(), r.sbx.network, "the new sandbox has the current network rule")
			assert.Contains(t, prompt, tc.wantPrompt)
			assert.Less(t, strings.Index(prompt, tc.wantPrompt), strings.Index(prompt, "done"),
				"the line comes before the message")

			sessions := 0
			for _, p := range statePosts(t, v) {
				if _, ok := p["runtime_session_id"]; ok {
					sessions++
				}
			}
			if tc.wantFresh {
				assert.Contains(t, prompt, "call: new")
				assert.Equal(t, 2, sessions, "the new session id is posted")
			} else {
				assert.Contains(t, prompt, "call: resume", "the same session is reopened")
				assert.Equal(t, 1, sessions)
			}
			if tc.stopAsking {
				mode, err := os.ReadFile(filepath.Join(h.repo, ".fakeacp", "mode-"+v.SessionID))
				require.NoError(t, err)
				assert.Equal(t, "bypassPermissions", string(mode), "the start's plan mode does not replace it")
			}
		})
	}
}

func TestRunner_restartCancelled(t *testing.T) {
	t.Parallel()

	rr := newRestartRun(t, func(now hoststate.Protection) hoststate.Protection { return now })
	h := rr.h

	var r *runner
	h.opts.RestartStep = func(step string) {
		if step == "started" {
			assert.Eventually(t, func() bool { return len(pids(t, h.repo)) == 2 }, runWait, 10*time.Millisecond)
			r.markStopping("", stopGrace)
			go r.stop("", cancelWait, stopGrace)
		}
	}
	r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Work",
		Instruction: "#fake mcp post_message {\"kind\":\"question\"}"}}, false)
	waitState(t, h, run, fakedesklet.RunWaiting, 3)

	_, err := h.dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
		c.Protection.Read = append(c.Protection.Read, t.TempDir())
		return nil
	})
	require.NoError(t, err)
	h.srv.SendMessage(run, fakedesklet.Message{Text: "done\n#fake say never"})
	h.deliver(t, r, run)
	waitRun(t, r)

	require.Len(t, rr.started(), 2, "the second agent started before the cancel")
	ps := pids(t, h.repo)
	require.Len(t, ps, 2)
	for _, pid := range ps {
		require.Eventually(t, func() bool { _, err := proc.Identity(pid); return err != nil }, runWait, 10*time.Millisecond,
			"no agent is left running")
	}
	assert.NotContains(t, eventTexts(t, h.srv.Run(run), "message"), "never", "the message is never prompted")
}
