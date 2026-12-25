package host

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/acp/acptest"
	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/folders/gittest"
	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/proc"
	"github.com/desklet-io/desklet/internal/review"
	"github.com/desklet-io/desklet/internal/runtimes"
	"github.com/desklet-io/desklet/internal/sandbox"
)

const realKey = "real-model-key"

type vendor struct {
	*httptest.Server

	mu   sync.Mutex
	keys []string
}

func newVendor(t *testing.T) *vendor {
	t.Helper()
	v := &vendor{}
	v.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.mu.Lock()
		v.keys = append(v.keys, r.Header.Get("X-Api-Key"))
		v.mu.Unlock()
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(v.Close)
	return v
}

func (v *vendor) Keys() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.keys
}

func noWrap(*exec.Cmd, sandbox.Policy) error { return nil }

func realWrap(t *testing.T) (wrap func(*exec.Cmd, sandbox.Policy) error, sandboxed bool) {
	t.Helper()
	if err := sandbox.Available(t.Context()); err != nil {
		if os.Getenv("DESKLET_REQUIRE_SANDBOX") == "1" {
			t.Fatalf("the sandbox is required here: %v", err)
		}
		return noWrap, false
	}
	return sandbox.Wrap, true
}

func protectedOn() *Evaluation {
	return &Evaluation{State: hoststate.ProtectionOn, Mechanism: mechanismFor(runtime.GOOS)}
}

func (h *harness) protectedRuntime(t *testing.T, upstream string, key bool, flags ...string) runtimes.Detected {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no protected runs")
	}
	spec := runtimes.Spec{
		ID: "fake", Name: "Fake agent", Program: acptest.Build(t), VersionArgs: []string{"--version"},
		NativeArgs: flags, HomeEnv: "FAKE_ACP_HOME", PassEnv: []string{"FAKE_ACP_RECORD"}, Modes: []string{"plan"},
		AskMode:  "plan",
		SignedIn: func(context.Context, runtimes.Run, string) bool { return false },
		Vendor: &gateway.Vendor{Upstream: upstream, KeyHeaders: map[gateway.KeyKind]string{gateway.KeyAPI: "X-Api-Key"},
			Routes: []gateway.Route{{Method: "POST", Path: "/v1/messages"}}},
		KeyEnv: map[gateway.KeyKind]string{gateway.KeyAPI: "FAKE_ACP_MODEL_KEY"},
		Home: runtimes.Home{Owned: func(modelURL, _ string, _ runtimes.Prefs) map[string][]byte {
			return map[string][]byte{"settings.json": []byte(modelURL)}
		}},
		ProtectedEnv: func(modelURL, _ string) []string { return []string{"FAKE_ACP_MODEL_URL=" + modelURL} },
	}
	if key {
		require.NoError(t, spec.SaveKey(h.dir, gateway.KeyAPI, realKey))
	}

	rt := runtimes.Detect(t.Context(), []runtimes.Spec{spec}, h.dir, append(os.Environ(), h.env...))[0]
	require.True(t, rt.Runnable(), rt.Problem)
	return rt
}

func (h *harness) useSandbox(t *testing.T, wrap func(*exec.Cmd, sandbox.Policy) error) {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	h.opts.Exe, h.opts.Env, h.opts.Wrap = exe, os.Environ(), wrap
}

func TestRunner_protected(t *testing.T) {
	t.Parallel()

	wrap, sandboxed := realWrap(t)
	if !sandboxed {
		t.Skip("the sandbox is unavailable here")
	}

	h := newHarness(t)
	h.useSandbox(t, wrap)
	h.opts.Leader = runtime.GOOS == "darwin"
	model := newVendor(t)
	rt := h.protectedRuntime(t, model.URL, true)
	h.rt, h.protected = &rt, true

	canary := filepath.Join(t.TempDir(), "canary.txt")
	require.NoError(t, os.WriteFile(canary, []byte("secret"), 0o600))
	gittest.Run(t, h.repo, "config", "user.email", "person@example.com")
	require.NoError(t, os.RemoveAll(filepath.Join(h.repo, ".git", "objects", "info")))
	script := strings.Join([]string{
		"#fake read " + canary,
		"#fake write .git/hooks/pre-commit planted",
		"#fake write .git/objects/info/alternates /elsewhere",
		"#fake env GIT_CONFIG_KEY_4",
		"#fake write inside.txt fine",
		"#fake fetch https://denied.test/",
		"#fake fetch http://denied.test/again",
		"#fake model",
		"#fake env FAKE_ACP_MODEL_KEY",
		"#fake env GIT_AUTHOR_EMAIL",
		"#fake env HTTPS_PROXY",
		"#fake mcp put_item {\"title\":\"Result\"}",
	}, "\n")
	r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Work", Instruction: script}}, false)
	waitRun(t, r)

	v := h.srv.Run(run)
	require.Equal(t, fakedesklet.RunFinished, v.State, v.Error)
	said := strings.ReplaceAll(eventTexts(t, v, "message"), "|", "")

	assert.Contains(t, said, "read failed", "a file outside the folder is unreadable")
	assert.NotContains(t, said, "secret")
	assert.Contains(t, said, "write failed", "a git hook cannot be planted")
	assert.NoFileExists(t, filepath.Join(h.repo, ".git", "hooks", "pre-commit"))
	assert.FileExists(t, filepath.Join(h.repo, "inside.txt"))
	assert.NotContains(t, said, "wrote .git/objects/info/alternates", "the store's info folder is closed even when it was missing")
	assert.Contains(t, said, "GIT_CONFIG_KEY_4=pack.writeReverseIndex", "git does not write store caches")

	assert.Contains(t, said, "Forbidden", "the proxy refuses a name outside the network rule")
	assert.Contains(t, said, "fetch 403")
	assert.Regexp(t, `HTTPS_PROXY=http://desklet:[A-Z2-7]{26}@127\.0\.0\.1:\d+`, said,
		"the run's proxy URL carries its own secret")
	assert.Equal(t, "Blocked a connection to denied.test: not allowed by this computer's network rule.|",
		eventTexts(t, v, "error"), "one event per denied name")

	assert.Contains(t, said, `model 200 {"ok":true}`)
	assert.Equal(t, []string{realKey}, model.Keys(), "the vendor gets the stored key, not the dummy")
	assert.Contains(t, said, "FAKE_ACP_MODEL_KEY=desklet")
	assert.NotContains(t, said, realKey)
	assert.Contains(t, said, "GIT_AUTHOR_EMAIL=person@example.com", "commits keep the person's identity")

	assert.Equal(t, []mcpCall{{Tool: "put_item", Run: run, Args: `{"title":"Result"}`}}, h.desk.Calls())
}

func TestRunner_protectedHomes(t *testing.T) {
	t.Parallel()

	wraps := map[string]func(*exec.Cmd, sandbox.Policy) error{"selection": noWrap}
	if wrap, sandboxed := realWrap(t); sandboxed {
		wraps["sandbox"] = wrap
	}
	for name, wrap := range wraps {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.useSandbox(t, wrap)
			rt := h.protectedRuntime(t, newVendor(t).URL, true)
			rt.Launch = append(slices.Clone(rt.Launch), "-home-sessions")
			h.rt, h.protected = &rt, true
			agent := fakedesklet.StartAgent{ID: "agt_home"}
			guest := fakedesklet.From{Role: "guest", Name: "Bob"}

			homeA, err := h.dir.TaskHome(hoststate.HomeKey{Runtime: "fake", Agent: "agt_home", Task: "tsk_a",
				Class: hoststate.HomeOwner}, "run_old", "boot1")
			require.NoError(t, err)
			homeB, err := h.dir.TaskHome(hoststate.HomeKey{Runtime: "fake", Agent: "agt_home", Task: "tsk_b",
				Class: hoststate.HomeShared}, "run_old", "boot1")
			require.NoError(t, err)

			r, a := h.start(t, fakedesklet.StartRun{Agent: agent, Task: fakedesklet.StartTask{ID: "tsk_a", Title: "Work",
				Instruction: "#fake write $FAKE_ACP_HOME/note.txt secret"}}, false)
			waitRun(t, r)
			va := h.srv.Run(a)
			require.Equal(t, fakedesklet.RunFinished, va.State, va.Error)
			require.FileExists(t, filepath.Join(homeA, "note.txt"))

			r, b := h.start(t, fakedesklet.StartRun{Agent: agent, Task: fakedesklet.StartTask{ID: "tsk_b", Title: "Work",
				From: guest, Instruction: "#fake read " + filepath.Join(homeA, "note.txt") + "\n#fake env FAKE_ACP_HOME"}}, false)
			waitRun(t, r)
			vb := h.srv.Run(b)
			require.Equal(t, fakedesklet.RunFinished, vb.State, vb.Error)
			said := strings.ReplaceAll(eventTexts(t, vb, "message"), "|", "")
			assert.Contains(t, said, "FAKE_ACP_HOME="+homeB, "a guest's task gets its own home")
			if name == "sandbox" {
				assert.Contains(t, said, "read failed", "another task's home is unreadable")
				assert.NotContains(t, said, "secret")
			}

			r, steal := h.start(t, fakedesklet.StartRun{Agent: agent, Task: fakedesklet.StartTask{ID: "tsk_b", Title: "Work",
				From: guest, Instruction: "#fake say again"}, Resume: &fakedesklet.StartResume{Session: va.SessionID},
				FollowUp: &fakedesklet.FollowUp{Text: "#fake say again", From: guest}}, false)
			waitRun(t, r)
			vs := h.srv.Run(steal)
			require.Equal(t, fakedesklet.RunFinished, vs.State, vs.Error)
			assert.Contains(t, eventTexts(t, vs, "status"), statusNewSess, "another task's session does not reopen")

			r, follow := h.start(t, fakedesklet.StartRun{Agent: agent, Task: fakedesklet.StartTask{ID: "tsk_a", Title: "Work",
				Instruction: "#fake say again"}, Resume: &fakedesklet.StartResume{Session: va.SessionID},
				FollowUp: &fakedesklet.FollowUp{Text: "#fake say again", From: fakedesklet.From{Role: "owner", Name: "Owner"}}}, false)
			waitRun(t, r)
			vf := h.srv.Run(follow)
			require.Equal(t, fakedesklet.RunFinished, vf.State, vf.Error)
			assert.Contains(t, eventTexts(t, vf, "status"), statusResumed, "the owner's follow-up keeps its session")
			assert.Equal(t, va.SessionID, vf.SessionID)
		})
	}
}

func TestRunner_protectedReflogLink(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("git's shell on Windows copies a file for ln -s")
	}
	h := newHarness(t)
	h.useSandbox(t, noWrap)
	rt := h.protectedRuntime(t, newVendor(t).URL, true)
	h.rt, h.protected = &rt, true
	canary := filepath.Join(t.TempDir(), "canary")
	require.NoError(t, os.WriteFile(canary, []byte("mine\n"), 0o600))

	script := `#fake exec git checkout -q -b other && ln -sf ` + canary + ` "$(git rev-parse --git-dir)/logs/HEAD"`
	r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{ID: "tsk_01ABCDEF", Title: "Work",
		Instruction: script}}, true)
	waitRun(t, r)

	v := h.srv.Run(run)
	require.Equal(t, fakedesklet.RunFinished, v.State, v.Error)
	assert.Contains(t, eventTexts(t, v, "error"), "Desklet removed them.")
	got, err := os.ReadFile(canary)
	require.NoError(t, err)
	assert.Equal(t, "mine\n", string(got), "putting the copy back on its branch writes no log line through the link")
}

func TestRunner_protectedGitChecks(t *testing.T) {
	t.Parallel()

	commit := "#fake exec git -c user.name=p -c user.email=p@p commit -q --allow-empty -m more"
	tests := []struct {
		name      string
		worktrees bool
		feature   bool
		branch    string
		script    string
		wantError string
		removed   string
	}{
		{name: "a planted redirect file is removed and reported", script: "#fake write .git/config.worktree x",
			wantError: "The agent created git files that can redirect git: .git/config.worktree. Desklet removed them.|",
			removed:   ".git/config.worktree"},
		{name: "a planted git admin link is removed and reported", script: "#fake link ../.. .git/worktrees",
			wantError: "The agent created git files that can redirect git: .git/worktrees. Desklet removed them.|",
			removed:   ".git/worktrees"},
		{name: "a moved branch of a finished copy is reported", worktrees: true, branch: "desklet/done",
			script:    "#fake exec git update-ref refs/heads/desklet/done HEAD~1",
			wantError: "The agent changed git refs other than its own: refs/heads/desklet/done.|"},
		{name: "in place: another branch moved", feature: true, script: "#fake exec git update-ref refs/heads/master HEAD",
			wantError: "The agent changed git refs other than its own: refs/heads/master.|"},
		{name: "in place: commit on the checked-out branch", feature: true, script: commit},
		{name: "copy: a commit on its own branch is put back", worktrees: true, script: commit,
			wantError: "Fake agent moved the task's branch; Desklet put it back.|"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.useSandbox(t, noWrap)
			rt := h.protectedRuntime(t, newVendor(t).URL, true)
			h.rt, h.protected = &rt, true
			if tc.branch != "" {
				gittest.Run(t, h.repo, "commit", "-q", "--allow-empty", "-m", "two")
				gittest.Run(t, h.repo, "branch", tc.branch)
			}
			if tc.feature {
				gittest.Run(t, h.repo, "checkout", "-q", "-b", "feature")
				gittest.Run(t, h.repo, "commit", "-q", "--allow-empty", "-m", "two")
			}

			r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{ID: "tsk_01ABCDEF", Title: "Work",
				Instruction: tc.script}}, tc.worktrees)
			waitRun(t, r)

			v := h.srv.Run(run)
			require.Equal(t, fakedesklet.RunFinished, v.State, v.Error)
			assert.Equal(t, tc.wantError, eventTexts(t, v, "error"))
			if tc.wantError == "" {
				assert.NotContains(t, signalKinds(v), "git_metadata")
				return
			}
			assert.Contains(t, signalKinds(v), "git_metadata", "the finding raises attention for review")
			if tc.removed != "" {
				_, err := os.Lstat(filepath.Join(h.repo, filepath.FromSlash(tc.removed)))
				assert.ErrorIs(t, err, fs.ErrNotExist)
			}
		})
	}
}

func TestRunner_protectedReadList(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	var policy sandbox.Policy
	h.useSandbox(t, func(_ *exec.Cmd, p sandbox.Policy) error {
		policy = p
		return nil
	})
	rt := h.protectedRuntime(t, newVendor(t).URL, true)
	h.rt, h.protected = &rt, true

	toolchain := t.TempDir()
	_, err := h.dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
		c.Protection.Read = []string{h.dir.Root(), toolchain}
		return nil
	})
	require.NoError(t, err)

	r, _ := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Work", Instruction: "#fake say ok"}}, false)
	waitRun(t, r)

	resolved, err := filepath.EvalSymlinks(toolchain)
	require.NoError(t, err)
	assert.Contains(t, policy.Read, resolved)
	root, err := filepath.EvalSymlinks(h.dir.Root())
	require.NoError(t, err)
	assert.NotContains(t, policy.Read, root, "a hand-edited read list never opens Desklet's own folder to a run")
}

func TestSupervisor_protected(t *testing.T) {
	t.Parallel()

	wrap, _ := realWrap(t)
	guest := fakedesklet.From{Role: "guest", Name: "Guest"}

	tests := []struct {
		name      string
		wrap      func(*exec.Cmd, sandbox.Policy) error
		noKey     bool
		flags     []string
		wantState string
		wantError string
		agentRan  bool
	}{
		{name: "a guest's task runs on a protected agent, with no unprotected switch", wrap: wrap,
			wantState: fakedesklet.RunFinished},
		{name: "a protected agent needs a stored key", wrap: wrap, noKey: true, wantState: fakedesklet.RunFailed,
			wantError: "Store a model key for Fake agent: run `desklet host login fake --key` in a terminal on Mac."},
		{name: "a refused key asks for a new key, not the program's own sign-in", wrap: wrap,
			flags: []string{"--auth-required"}, wantState: fakedesklet.RunFailed, agentRan: true,
			wantError: "Fake agent's model key was refused. Store a new one: run `desklet host login fake --key` in a terminal on Mac."},
		{name: "a failing sandbox never starts the agent unwrapped",
			wrap:      func(*exec.Cmd, sandbox.Policy) error { return errors.New("no sandbox here") },
			wantState: fakedesklet.RunFailed, wantError: "Could not start the agent in its sandbox: no sandbox here."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			s := newSupervisor(t, h, func(o *SupervisorOpts) {
				o.Exe, _ = os.Executable()
				o.Wrap = tc.wrap
			})
			_, err := h.dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
				c.UnprotectedAllowedAt = nil
				return nil
			})
			require.NoError(t, err)
			s.SetProtection(*protectedOn())
			s.SetRuntimes([]runtimes.Detected{h.protectedRuntime(t, newVendor(t).URL, !tc.noKey, tc.flags...)})

			st := startRun("#fake say done")
			st.Task.From = guest
			run := h.srv.StartRun(st)
			h.dispatch(t, s)
			waitState(t, h, run, tc.wantState, 1)

			assert.Equal(t, tc.wantError, h.srv.Run(run).Error)
			if tc.wantError != "" && !tc.agentRan {
				assert.Empty(t, pidsIfAny(t, h.repo), "the agent never ran")
			}
		})
	}

	for name, script := range map[string]string{
		"an empty account ends the turn":  "#fake model",
		"an empty account fails the turn": "#fake model\n#fake fail Quota exceeded. Check your plan and billing details.",
	} {
		t.Run(name+": the billing page, not the vendor's words", func(t *testing.T) {
			t.Parallel()

			empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"type":"insufficient_quota"}}`))
			}))
			t.Cleanup(empty.Close)
			h := newHarness(t)
			s := newSupervisor(t, h, func(o *SupervisorOpts) {
				o.Exe, _ = os.Executable()
				o.Wrap = wrap
			})
			s.SetProtection(*protectedOn())
			rt := h.protectedRuntime(t, empty.URL, true)
			rt.Spec.Vendor.Credits.Empty = `"insufficient_quota"`
			rt.Spec.KeyText, rt.Spec.BillingPage = "a fake key", "https://billing.example"
			s.SetRuntimes([]runtimes.Detected{rt})

			run := h.srv.StartRun(startRun(script))
			h.dispatch(t, s)
			waitState(t, h, run, fakedesklet.RunFailed, 1)

			assert.Equal(t, "Fake agent's model key has no credits left: protected runs need a fake key. "+
				"Add credits at https://billing.example, then retry.", h.srv.Run(run).Error)
		})
	}

	t.Run("a guest's message reaches a protected run", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := newSupervisor(t, h, func(o *SupervisorOpts) {
			o.Exe, _ = os.Executable()
			o.Wrap = wrap
		})
		s.SetProtection(*protectedOn())
		s.SetRuntimes([]runtimes.Detected{h.protectedRuntime(t, newVendor(t).URL, true)})

		run := h.srv.StartRun(startRun("#fake mcp post_message {\"kind\":\"question\"}"))
		h.dispatch(t, s)
		waitState(t, h, run, fakedesklet.RunWaiting, 3)

		h.srv.SendMessage(run, fakedesklet.Message{Text: "x\n#fake say from the guest", From: guest})
		h.dispatch(t, s)
		waitState(t, h, run, fakedesklet.RunFinished, 4)
		assert.Contains(t, strings.ReplaceAll(eventTexts(t, h.srv.Run(run), "message"), "|", ""), "from the guest")
	})
}

func TestRunner_protectedMode(t *testing.T) {
	t.Parallel()

	const fellBack = "Coder asks before each step on Mac|"
	tests := []struct {
		name        string
		unprotected bool
		offered     bool
		refuses     bool
		mode        string
		wantMode    string
		wantStatus  string
		wantError   string
	}{
		{name: "an offered bypass is set", offered: true, mode: "bypassPermissions", wantMode: "bypassPermissions"},
		{name: "a bypass the program refuses falls back", mode: "bypassPermissions", wantMode: "default",
			wantStatus: fellBack},
		{name: "a bypass the managed policy disables falls back", offered: true, refuses: true, mode: "bypassPermissions",
			wantMode: "default", wantStatus: fellBack},
		{name: "a bypass on a run no longer protected falls back", unprotected: true, offered: true,
			mode: "bypassPermissions", wantMode: "default", wantStatus: fellBack},
		{name: "a refused default still fails", mode: "acceptEdits",
			wantError: "Fake agent could not switch to the mode acceptEdits: it is not offered."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.useSandbox(t, noWrap)
			rt := h.protectedRuntime(t, newVendor(t).URL, true)
			rt.Spec.Modes = []string{"plan", "acceptEdits"}
			rt.Spec.DefaultMode = "default"
			rt.Spec.ProtectedModes = []string{"bypassPermissions"}
			rt.Spec.PolicyRefuses = func(context.Context, string) bool { return tc.refuses }
			if tc.offered {
				rt.Launch = append(slices.Clone(rt.Launch), "--bypass")
			}
			h.rt = &rt
			if !tc.unprotected {
				h.protected = true
			}

			r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Work", Instruction: "#fake say done"},
				Agent: fakedesklet.StartAgent{Name: "Coder", Options: map[string]any{"mode": tc.mode}}}, false)
			waitRun(t, r)

			v := h.srv.Run(run)
			assert.Equal(t, tc.wantError, v.Error)
			if tc.wantError != "" {
				return
			}
			require.Equal(t, fakedesklet.RunFinished, v.State)
			mode, err := os.ReadFile(filepath.Join(h.repo, ".fakeacp", "mode-"+v.SessionID))
			require.NoError(t, err)
			assert.Equal(t, tc.wantMode, string(mode))
			if tc.wantStatus != "" {
				assert.Contains(t, eventTexts(t, v, "status"), tc.wantStatus)
			} else {
				assert.NotContains(t, eventTexts(t, v, "status"), "asks before each step")
			}
		})
	}
}

func TestRunner_stopAsking(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		unprotected bool
		offered     bool
		wantMode    string
		wantStatus  bool
	}{
		{name: "a protected run stops asking before the answer", offered: true, wantMode: "bypassPermissions"},
		{name: "a refused switch only answers", wantMode: "default", wantStatus: true},
		{name: "an unprotected run keeps asking", unprotected: true, offered: true, wantMode: "default"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.useSandbox(t, noWrap)
			rt := h.protectedRuntime(t, newVendor(t).URL, true)
			rt.Spec.DefaultMode = "default"
			rt.Spec.ProtectedModes = []string{"bypassPermissions"}
			if tc.offered {
				rt.Launch = append(slices.Clone(rt.Launch), "--bypass")
			}
			h.rt = &rt
			if !tc.unprotected {
				h.protected = true
			}

			r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Work",
				Instruction: "#fake ask Edit a.go\n#fake mode"}, Agent: fakedesklet.StartAgent{Name: "Coder"}}, false)
			h.waitRequests(t, run, 1)
			h.srv.AnswerStopAsking(run, "p1", "allow")
			h.answers(t, run, r.answer)
			waitRun(t, r)

			v := h.srv.Run(run)
			require.Equal(t, fakedesklet.RunFinished, v.State)
			assert.Equal(t, "allowedmode "+tc.wantMode, strings.ReplaceAll(eventTexts(t, v, "message"), "|", ""),
				"the mode is set before the answer lets the agent go on")
			assert.Equal(t, tc.wantStatus, strings.Contains(eventTexts(t, v, "status"), "Coder asks before each step on Mac"))
		})
	}
}

func TestSupervisor_AnswerDoesNotBlock(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	s := newSupervisor(t, h, func(o *SupervisorOpts) {
		o.Exe, _ = os.Executable()
		o.Wrap = noWrap
	})
	s.SetProtection(*protectedOn())
	rt := h.protectedRuntime(t, newVendor(t).URL, true)
	rt.Spec.DefaultMode = "default"
	rt.Spec.ProtectedModes = []string{"bypassPermissions"}
	rt.Launch = append(slices.Clone(rt.Launch), "--bypass", "-mode-delay", "6s")
	s.SetRuntimes([]runtimes.Detected{rt})

	asking := h.srv.StartRun(startRun("#fake ask Edit a.go\n#fake say done"))
	other := h.srv.StartRun(startRun("#fake wait"))
	h.dispatch(t, s)
	h.waitRequests(t, asking, 1)
	waitState(t, h, other, fakedesklet.RunRunning, 1)

	h.srv.AnswerStopAsking(asking, "p1", "allow")
	h.srv.CancelRun(other)
	began := time.Now()
	h.dispatch(t, s)
	assert.Less(t, time.Since(began), 5*time.Second, "a slow mode switch does not hold up the next command")
	s.mu.Lock()
	stopping := s.active[other] != nil && s.active[other].stopping.Load()
	s.mu.Unlock()
	assert.True(t, stopping, "the cancel in the same batch is handled at once")

	waitState(t, h, asking, fakedesklet.RunFinished, 3)
}

func TestSupervisor_Answer(t *testing.T) {
	t.Parallel()

	guest := fakedesklet.From{Role: "guest", Name: "Guest"}
	owner := fakedesklet.From{Role: "owner", Name: "Owner"}

	tests := []struct {
		name      string
		protected bool
		from      *fakedesklet.From
		wantMode  string
		wantError string
	}{
		{name: "a guest's answer never reaches an unprotected run", from: &guest, wantMode: "default",
			wantError: "The answer from Guest did not reach the agent"},
		{name: "a guest cannot make a protected run stop asking", protected: true, from: &guest, wantMode: "default"},
		{name: "the owner makes a protected run stop asking", protected: true, from: &owner,
			wantMode: "bypassPermissions"},
		{name: "an answer with no author is the owner's", protected: true, wantMode: "bypassPermissions"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			s := newSupervisor(t, h, func(o *SupervisorOpts) {
				o.Exe, _ = os.Executable()
				o.Wrap = noWrap
			})
			if tc.protected {
				rt := h.protectedRuntime(t, newVendor(t).URL, true)
				rt.Spec.DefaultMode = "default"
				rt.Spec.ProtectedModes = []string{"bypassPermissions"}
				rt.Launch = append(slices.Clone(rt.Launch), "--bypass")
				s.SetProtection(*protectedOn())
				s.SetRuntimes([]runtimes.Detected{rt})
			}

			run := h.srv.StartRun(startRun("#fake ask Edit a.go\n#fake mode"))
			h.dispatch(t, s)
			h.waitRequests(t, run, 1)

			value := fakedesklet.AnswerValue{Option: "allow", StopAsking: true}
			if tc.from == nil {
				h.srv.AnswerStopAsking(run, "p1", "allow")
			} else {
				h.srv.AnswerAs(run, "p1", *tc.from, value)
			}
			h.dispatch(t, s)

			if tc.wantError != "" {
				require.Eventually(t, func() bool {
					return strings.Contains(eventTexts(t, h.srv.Run(run), "error"), tc.wantError)
				}, runWait, 10*time.Millisecond)
				assert.Empty(t, eventTexts(t, h.srv.Run(run), "message"), "the request is still waiting")
				h.srv.AnswerAs(run, "p1", owner, fakedesklet.AnswerValue{Option: "allow"})
				h.dispatch(t, s)
			}

			waitState(t, h, run, fakedesklet.RunFinished, 3)
			assert.Equal(t, "allowedmode "+tc.wantMode,
				strings.ReplaceAll(eventTexts(t, h.srv.Run(run), "message"), "|", ""))
		})
	}
}

type recordGateway struct {
	runGateway

	mu   sync.Mutex
	urls map[string]gateway.URLs
}

func (g *recordGateway) Add(run string, model *gateway.Model) (gateway.URLs, error) {
	urls, err := g.runGateway.Add(run, model)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.urls[run] = urls
	return urls, err
}

func (g *recordGateway) AddUnix(run, path string, model *gateway.Model) (gateway.URLs, error) {
	urls, err := g.runGateway.AddUnix(run, path, model)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.urls[run] = urls
	return urls, err
}

func (g *recordGateway) URLs(run string) (gateway.URLs, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	urls, ok := g.urls[run]
	return urls, ok
}

func TestSupervisor_protectedGatewayIsolation(t *testing.T) {
	t.Parallel()

	wrap, sandboxed := realWrap(t)
	if !sandboxed {
		t.Skip("the sandbox is unavailable here")
	}

	h := newHarness(t)
	gw := &recordGateway{runGateway: h.gw, urls: map[string]gateway.URLs{}}
	s := newSupervisor(t, h, func(o *SupervisorOpts) {
		o.Exe, _ = os.Executable()
		o.Wrap, o.Gateway = wrap, gw
	})
	_, err := h.dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
		c.UnprotectedAllowedAt = nil
		return nil
	})
	require.NoError(t, err)
	s.SetProtection(*protectedOn())
	s.SetRuntimes([]runtimes.Detected{h.protectedRuntime(t, newVendor(t).URL, true)})
	guest := fakedesklet.From{Role: "guest", Name: "Guest"}

	other := startRun("#fake sleep 30s")
	other.Task.From = guest
	runB := h.srv.StartRun(other)
	h.dispatch(t, s)
	var b gateway.URLs
	require.Eventually(t, func() bool {
		var ok bool
		b, ok = gw.URLs(runB)
		return ok && b.MCP != ""
	}, runWait, 10*time.Millisecond)

	attack := startRun("#fake fetch " + b.MCP + "\n#fake fetch " + b.Model + "/v1/messages")
	attack.Task.From = guest
	runA := h.srv.StartRun(attack)
	h.dispatch(t, s)
	waitState(t, h, runA, fakedesklet.RunFinished, 1)

	said := strings.ReplaceAll(eventTexts(t, h.srv.Run(runA), "message"), "|", "")
	assert.Equal(t, 2, strings.Count(said, "fetch "), said)
	assert.NotRegexp(t, `fetch 2\d\d`, said, "another run's gateway is unreachable or refuses its secrets")
	assert.Empty(t, h.desk.Calls(), "the desk never hears from another run's gateway")
	assert.Equal(t, fakedesklet.RunRunning, h.srv.Run(runB).State, "the other run was live during the attempt")
}

// the agent closes the supervisor's pipes, as a supervisor the agent killed would
func supervisorGone(cmd *exec.Cmd, _ sandbox.Policy) error {
	cmd.Args = append([]string{"/bin/sh", "-c", `exec 3<&- 4>&-; exec "$0" "$@"`, cmd.Path}, cmd.Args[1:]...)
	cmd.Path = "/bin/sh"
	return nil
}

func TestRunner_uncontained(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "darwin" {
		t.Skip("the supervisor runs on macOS only")
	}

	h := newHarness(t)
	s := newSupervisor(t, h, func(o *SupervisorOpts) {
		o.Exe, _ = os.Executable()
		o.Wrap, o.Leader = supervisorGone, true
	})
	_, err := h.dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
		c.Folders[0].InPlace = false
		return nil
	})
	require.NoError(t, err)
	s.SetProtection(*protectedOn())
	s.SetRuntimes([]runtimes.Detected{h.protectedRuntime(t, newVendor(t).URL, true)})

	st := startRun("#fake write notes.txt from the agent\n#fake say done")
	st.Task.ID = "tsk_copy"
	run := h.supervisedRun(t, s, st)
	s.runs.Wait()

	v := h.srv.Run(run)
	assert.Equal(t, errorUncontained+" "+errorCannotApply+"|", eventTexts(t, v, "error"))
	assert.Empty(t, v.Files, "files a leftover process may still change are not read for the review")
	assert.Contains(t, signalDetail(v, review.KindChangesUnavailable), textNotFrozen)
	w, ok, err := h.dir.LoadWorktree(st.Task.ID)
	require.NoError(t, err)
	require.True(t, ok, "a copy the agent may still change is kept")
	assert.Empty(t, w.Reviewed, "a copy that may change after the review cannot be applied")
	assert.True(t, proc.SameBoot(w.LeftoverBoot), "the copy waits for a restart before it is removed")
	assert.DirExists(t, filepath.Join(h.repo, ".desklet", "worktrees", st.Task.ID))
	tmp, err := h.dir.RunTemp(run)
	require.NoError(t, err)
	assert.DirExists(t, tmp, "leftover processes may still work in the run's temp folder")
	assert.FileExists(t, tmp+".boot", "the next host start after a restart removes it")
}

func TestSupervisor_pickWay(t *testing.T) {
	t.Parallel()

	signIn := runtimes.Way{Payment: runtimes.PaymentChatGPT, Ready: true}
	key := runtimes.Way{Payment: runtimes.PaymentKey, Ready: true}
	noSignIn := runtimes.Way{Payment: runtimes.PaymentChatGPT}
	refused := runtimes.Way{Payment: runtimes.PaymentChatGPT, Refused: true}
	noKey := runtimes.Way{Payment: runtimes.PaymentKey}
	spec := runtimes.Spec{ID: "codex", Name: "Codex"}

	tests := []struct {
		name    string
		ways    []runtimes.Way
		chosen  runtimes.Payment
		offers  runtimes.Payment
		want    runtimes.Payment
		refusal string
	}{
		{name: "the plan comes first", ways: []runtimes.Way{signIn, key}, want: runtimes.PaymentChatGPT},
		{name: "the model picks the only way that offers it", ways: []runtimes.Way{signIn, key},
			offers: runtimes.PaymentKey, want: runtimes.PaymentKey},
		{name: "no way offers the model: the first ready one", ways: []runtimes.Way{signIn, noKey},
			offers: runtimes.PaymentKey, want: runtimes.PaymentChatGPT},
		{name: "an explicit key never falls back to the plan", ways: []runtimes.Way{signIn, noKey},
			chosen:  runtimes.PaymentKey,
			refusal: "Store a model key for Codex: run `desklet host login codex --key` in a terminal on laptop."},
		{name: "an explicit plan never falls back to the key", ways: []runtimes.Way{noSignIn, key},
			chosen: runtimes.PaymentChatGPT, refusal: "Sign in to Codex: run `desklet host login codex` in a terminal on laptop."},
		{name: "a refused sign-in asks to sign in again", ways: []runtimes.Way{refused, key}, chosen: runtimes.PaymentChatGPT,
			refusal: "Sign in to Codex again: run `desklet host login codex` in a terminal on laptop."},
		{name: "no way at all names both", ways: []runtimes.Way{noSignIn, noKey},
			refusal: "Sign in to Codex: run `desklet host login codex` in a terminal on laptop. " +
				"Or store an API key: run `desklet host login codex --key` there."},
		{name: "a way the program does not have", ways: []runtimes.Way{key}, chosen: runtimes.PaymentChatGPT,
			refusal: `Codex on laptop cannot pay with "chatgpt".`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			offers := func(p runtimes.Payment) bool { return tt.offers == "" || p == tt.offers }
			got, ok := pickWay(tt.ways, tt.chosen, offers)
			if tt.refusal != "" {
				require.False(t, ok)
				assert.Equal(t, tt.refusal, wayRefusal(spec, tt.ways, tt.chosen, "laptop"))
				return
			}
			require.True(t, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

type channel struct {
	*httptest.Server

	mu    sync.Mutex
	calls []string
}

func newChannel(t *testing.T, status int, body string) *channel {
	t.Helper()
	c := &channel{}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.calls = append(c.calls, r.Header.Get("Authorization")+"|"+r.Header.Get("ChatGPT-Account-Id"))
		c.mu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(cmp.Or(body, `{"ok":true}`)))
	}))
	t.Cleanup(c.Close)
	return c
}

func (c *channel) Calls() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func TestSupervisor_offersModel(t *testing.T) {
	t.Parallel()

	dir, err := hoststate.Open(t.TempDir())
	require.NoError(t, err)
	rt := runtimes.Detected{Spec: runtimes.Spec{ID: "codex"}}
	at := time.Now()
	require.NoError(t, runtimes.SaveOffer(dir, "codex", runtimes.PaymentChatGPT,
		runtimes.Offer{Models: []runtimes.Model{{Value: "gpt-6-sol"}}, At: at}))
	require.NoError(t, runtimes.SaveOffer(dir, "codex", runtimes.PaymentKey,
		runtimes.Offer{Models: []runtimes.Model{{Value: "gpt-5.5"}}, At: at}))
	s := &Supervisor{opts: SupervisorOpts{Dir: dir}}

	offers := s.offersModel(rt, "gpt-5.5")
	assert.False(t, offers(runtimes.PaymentChatGPT), "the plan does not serve the key's model")
	assert.True(t, offers(runtimes.PaymentKey))
	assert.True(t, s.offersModel(rt, "gpt-6-sol")(runtimes.PaymentChatGPT))

	require.NoError(t, runtimes.SaveOffer(dir, "codex", runtimes.PaymentChatGPT, runtimes.Offer{Models: []runtimes.Model{}, At: at}))
	assert.False(t, s.offersModel(rt, "gpt-5.5")(runtimes.PaymentChatGPT),
		"a plan that listed no models does not offer the model, as the server sees it")

	require.NoError(t, os.RemoveAll(filepath.Join(dir.Root(), "runtimes")))
	assert.True(t, s.offersModel(rt, "gpt-5.5")(runtimes.PaymentChatGPT), "an unread list is not ruled out")
}

func (h *harness) chatGPTRuntime(t *testing.T, upstream, tokenURL, access string) runtimes.Detected {
	t.Helper()
	rt := h.protectedRuntime(t, newVendor(t).URL, false)
	rt.Spec.ChatGPT = &runtimes.ChatGPT{Upstream: upstream, Routes: []gateway.Route{{Method: "POST", Path: "/v1/messages"}},
		TokenURL: tokenURL, ClientID: "app_test"}
	rt.Spec.KeyEnv[gateway.KeyChatGPT] = "FAKE_ACP_MODEL_KEY"
	rt.ChatGPT = runtimes.NewChatGPTSource(runtimes.ChatGPTSourceOpts{
		Dir: h.dir, Runtime: rt.Spec.ID, ChatGPT: rt.Spec.ChatGPT, HTTP: http.DefaultClient,
	})

	idToken := "e30.eyJodHRwczovL2FwaS5vcGVuYWkuY29tL2F1dGgiOnsiY2hhdGdwdF9hY2NvdW50X2lkIjoiYWNjIn19.sig"
	auth := `{"auth_mode":"chatgpt","tokens":{"id_token":"` + idToken + `","access_token":"` + access +
		`","refresh_token":"r1","account_id":"acc"}}`
	path := filepath.Join(h.dir.Root(), "runtimes", rt.Spec.ID, "auth.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(auth), 0o600))
	return rt
}

func TestSupervisor_protectedChatGPT(t *testing.T) {
	t.Parallel()

	wrap, _ := realWrap(t)
	access := "e30.eyJleHAiOjQxMDI0NDQ4MDB9.sig"
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(refusing.Close)

	tests := []struct {
		name      string
		status    int
		body      string
		payment   string
		wantState string
		wantError string
		wantCalls []string
	}{
		{name: "a sign-in-only run pays with the plan", status: http.StatusOK, wantState: fakedesklet.RunFinished,
			wantCalls: []string{"Bearer " + access + "|acc"}},
		{name: "an explicit key with only a sign-in is refused and never runs", status: http.StatusOK, payment: "key",
			wantState: fakedesklet.RunFailed,
			wantError: "Store a model key for Fake agent: run `desklet host login fake --key` in a terminal on Mac."},
		{name: "a refused sign-in asks to sign in again", status: http.StatusUnauthorized, wantState: fakedesklet.RunFailed,
			wantError: "Sign in to Fake agent again: run `desklet host login fake` in a terminal on Mac.",
			wantCalls: []string{"Bearer " + access + "|acc"}},
		{name: "a plan without the program fails instead of waiting", status: http.StatusTooManyRequests,
			body: `{"error":{"code":"usage_not_included"}}`, wantState: fakedesklet.RunFailed,
			wantError: "Your ChatGPT plan does not include Fake agent. Use a plan that does, or pay with an API key: " +
				"store one with `desklet host login fake --key` in a terminal on Mac and choose API key in the agent's settings.",
			wantCalls: []string{"Bearer " + access + "|acc"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			s := newSupervisor(t, h, func(o *SupervisorOpts) {
				o.Exe, _ = os.Executable()
				o.Wrap = wrap
			})
			s.SetProtection(*protectedOn())
			ch := newChannel(t, tt.status, tt.body)
			s.SetRuntimes([]runtimes.Detected{h.chatGPTRuntime(t, ch.URL, refusing.URL, access)})

			st := startRun("#fake model\n#fake env FAKE_ACP_MODEL_KEY")
			if tt.payment != "" {
				st.Agent.Options = map[string]any{"payment": tt.payment}
			}
			run := h.srv.StartRun(st)
			h.dispatch(t, s)
			waitState(t, h, run, tt.wantState, 1)

			v := h.srv.Run(run)
			assert.Equal(t, tt.wantError, v.Error)
			assert.Equal(t, tt.wantCalls, ch.Calls())
			if tt.wantCalls == nil {
				assert.Empty(t, pidsIfAny(t, h.repo), "the agent never ran")
				return
			}
			if tt.wantError == "" {
				assert.Contains(t, strings.ReplaceAll(eventTexts(t, v, "message"), "|", ""), "FAKE_ACP_MODEL_KEY=desklet")
			}
			assertNoToken(t, filepath.Join(h.dir.Root(), "homes"), access)
		})
	}
}

func assertNoToken(t *testing.T, root, token string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		assert.NotContains(t, string(data), token, path)
		return nil
	})
	require.NoError(t, err)
}
