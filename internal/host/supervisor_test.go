package host

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/acp/acptest"
	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/folders/gittest"
	"github.com/desklet-io/desklet/internal/forge"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/proc"
	"github.com/desklet-io/desklet/internal/runtimes"
	"github.com/desklet-io/desklet/internal/sandbox"
)

const stopText = "Desklet stopped on the computer while the agent was working."

func newSupervisor(t *testing.T, h *harness, change func(*SupervisorOpts)) *Supervisor {
	t.Helper()
	_, err := h.dir.UpdateConfig(context.Background(), func(c *hoststate.Config) error {
		now := time.Now()
		c.UnprotectedAllowedAt = &now
		c.Folders = []hoststate.Folder{{Path: h.repo, Label: "repo", Git: true, InPlace: true}}
		return nil
	})
	require.NoError(t, err)

	opts := SupervisorOpts{
		API: h.api, Gateway: h.gw, Dir: h.dir, Worktrees: h.opts.Worktrees, copies: h.copies, Log: h.opts.Log, Version: "1.0.0",
		StartTimeout: agentStartWait, Backoff: time.Millisecond, Forge: fakeForge{state: forge.StateReady},
	}
	if change != nil {
		change(&opts)
	}

	s := NewSupervisor(opts)
	s.SetReport(h.srv.HostID(), "Mac", map[string]hoststate.Folder{h.fld: {Path: h.repo, Label: "repo"}})
	s.SetRuntimes([]runtimes.Detected{h.runtime(t)})
	t.Cleanup(func() { s.StopAll(context.Background(), stopText) })
	return s
}

func decode(t *testing.T, c fakedesklet.Command) any {
	t.Helper()
	v, err := hostapi.Command{Seq: c.Seq, Kind: c.Kind, Run: c.Run, Payload: c.Payload}.Decode()
	require.NoError(t, err)
	return v
}

func (h *harness) dispatch(t *testing.T, s *Supervisor) {
	t.Helper()
	for _, c := range h.srv.Commands() {
		if h.delivered[c.Seq] {
			continue
		}
		h.delivered[c.Seq] = true

		switch v := decode(t, c).(type) {
		case *hostapi.Start:
			s.Start(context.Background(), c.Seq, *v)
		case *hostapi.Cancel:
			s.Cancel(v.Run)
		case *hostapi.Message:
			h.results[c.Seq], _ = s.Message(*v)
		case *hostapi.Answer:
			h.results[c.Seq], _ = s.Answer(*v)
		case *hostapi.Ask:
			s.Ask(context.Background(), c.Seq, *v)
		case *hostapi.CopyCommand:
			s.Copy(*v)
		case *hostapi.DeliverCommand:
			s.Deliver(*v)
		case *hostapi.DeleteBranchCommand:
			s.DeleteBranch(*v)
		case *hostapi.RemoveCommand:
			s.RemoveFolder(context.Background(), v.Folder)
		}
	}
}

func startRun(instruction string) fakedesklet.StartRun {
	return fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Work", Instruction: instruction},
		Agent: fakedesklet.StartAgent{Runtime: "fake"}}
}

func waitState(t *testing.T, h *harness, run, state string, posts int) {
	t.Helper()
	if !assert.Eventually(t, func() bool {
		v := h.srv.Run(run)
		return v.State == state && len(statePosts(t, v)) >= posts
	}, runWait, 10*time.Millisecond) {
		t.Fatalf("run %s never reached %s: %+v", run, state, h.srv.Run(run))
	}
}

func waitIdle(t *testing.T, s *Supervisor) {
	t.Helper()
	require.Eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.active) == 0
	}, runWait, 10*time.Millisecond)
}

func pidsIfAny(t *testing.T, dir string) []int {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, ".fakeacp")); os.IsNotExist(err) {
		return nil
	}
	return pids(t, dir)
}

func pids(t *testing.T, dir string) []int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, ".fakeacp"))
	require.NoError(t, err)
	out := make([]int, 0, len(entries))
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, pid)
		}
	}
	return out
}

func TestSupervisor_Start(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		change    func(*SupervisorOpts)
		setup     func(t *testing.T, h *harness, s *Supervisor, st *fakedesklet.StartRun)
		wantState string
		wantError string
	}{
		{name: "the owner's task runs", wantState: fakedesklet.RunFinished},
		{name: "a guest's task is refused",
			setup: func(_ *testing.T, _ *harness, _ *Supervisor, st *fakedesklet.StartRun) {
				st.Task.From = fakedesklet.From{Role: "guest", Name: "Guest"}
			},
			wantState: fakedesklet.RunFailed,
			wantError: "This agent is not protected on Mac, so it takes tasks only from its owner."},
		{name: "a guest's returned comment on the owner's task is refused",
			setup: func(_ *testing.T, _ *harness, _ *Supervisor, st *fakedesklet.StartRun) {
				st.Returned = &fakedesklet.StartComment{Comment: "#fake say leaked", From: fakedesklet.From{Role: "guest"},
					Remarks: []fakedesklet.Remark{}}
			},
			wantState: fakedesklet.RunFailed,
			wantError: "This agent is not protected on Mac, so it takes tasks only from its owner."},
		{name: "no unprotected switch",
			setup: func(t *testing.T, h *harness, s *Supervisor, _ *fakedesklet.StartRun) {
				s.SetProtection(unprotected(t.Context()))
				_, err := h.dir.UpdateConfig(context.Background(), func(c *hoststate.Config) error {
					c.UnprotectedAllowedAt = nil
					return nil
				})
				require.NoError(t, err)
			},
			wantState: fakedesklet.RunFailed,
			wantError: "Agents on Mac are not protected (no sandbox in tests). Fix it with `desklet host doctor`, " +
				"or run `desklet host allow-unprotected` there."},
		{name: "a folder removed from the config",
			setup: func(t *testing.T, h *harness, _ *Supervisor, _ *fakedesklet.StartRun) {
				_, err := h.dir.UpdateConfig(context.Background(), func(c *hoststate.Config) error {
					c.Folders = nil
					return nil
				})
				require.NoError(t, err)
			},
			wantState: fakedesklet.RunFailed, wantError: "This agent's folder is no longer on Mac."},
		{name: "an unknown folder is re-reported once, then found",
			setup: func(_ *testing.T, h *harness, s *Supervisor, _ *fakedesklet.StartRun) {
				s.SetReport(h.srv.HostID(), "Mac", nil)
				s.opts.Rereport = func(context.Context) error {
					s.SetReport(h.srv.HostID(), "Mac", map[string]hoststate.Folder{h.fld: {Path: h.repo}})
					return nil
				}
			},
			wantState: fakedesklet.RunFinished},
		{name: "a runtime the registry does not know",
			setup:     func(_ *testing.T, _ *harness, _ *Supervisor, st *fakedesklet.StartRun) { st.Agent.Runtime = "nope" },
			wantState: fakedesklet.RunFailed,
			wantError: "nope is not ready on Mac: Desklet does not know this program."},
		{name: "a runtime that is not installed",
			setup: func(_ *testing.T, _ *harness, s *Supervisor, _ *fakedesklet.StartRun) {
				s.SetRuntimes([]runtimes.Detected{{Spec: runtimes.Spec{ID: "fake", Name: "Fake agent"},
					Problem: "Fake agent is not installed"}})
			},
			wantState: fakedesklet.RunFailed,
			wantError: "Fake agent is not ready on Mac: Fake agent is not installed."},
		{name: "a runtime that is not signed in",
			setup: func(t *testing.T, h *harness, s *Supervisor, _ *fakedesklet.StartRun) {
				rt := h.runtime(t)
				rt.SignedIn = false
				s.SetRuntimes([]runtimes.Detected{rt})
			},
			wantState: fakedesklet.RunFailed, wantError: "Sign in to Fake agent: run `desklet host login fake` in a terminal on Mac."},
		{name: "max_runs reached",
			change: func(o *SupervisorOpts) { o.MaxRuns = 1 },
			setup: func(t *testing.T, h *harness, s *Supervisor, _ *fakedesklet.StartRun) {
				busy := h.srv.StartRun(startRun("#fake wait"))
				h.dispatch(t, s)
				waitState(t, h, busy, fakedesklet.RunRunning, 2)
			},
			wantState: fakedesklet.RunFailed, wantError: "Mac is already running 1 task."},
		{name: "a run id the host cannot use",
			setup:     func(_ *testing.T, _ *harness, _ *Supervisor, st *fakedesklet.StartRun) { st.Run = "bad.id" },
			wantState: fakedesklet.RunFailed, wantError: textBadRun},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			s := newSupervisor(t, h, tt.change)
			st := startRun("#fake say done")
			if tt.setup != nil {
				tt.setup(t, h, s, &st)
			}

			agents := len(pidsIfAny(t, h.repo))
			run := h.srv.StartRun(st)
			h.dispatch(t, s)
			waitState(t, h, run, tt.wantState, 1)

			v := h.srv.Run(run)
			assert.Equal(t, tt.wantError, v.Error)
			if tt.wantError != "" {
				assert.Len(t, statePosts(t, v), 1, "a refused start posts only failed")
				assert.Len(t, pidsIfAny(t, h.repo), agents, "a refused start runs nothing")
				require.Eventually(t, func() bool {
					runs, err := h.dir.Runs()
					return err == nil && !slices.ContainsFunc(runs, func(r hoststate.Run) bool { return r.Run == run })
				}, runWait, 10*time.Millisecond, "the refused run's record goes once its failure is posted")
			}
		})
	}

	t.Run("an offer read leaves a server run named like it alone", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := newSupervisor(t, h, nil)
		st := startRun("#fake wait")
		st.Run = "offer-fake"
		run := h.srv.StartRun(st)
		h.dispatch(t, s)
		waitState(t, h, run, fakedesklet.RunRunning, 2)

		tmp, err := h.dir.RunTemp(run)
		require.NoError(t, err)
		require.DirExists(t, tmp)

		offer := readOffer(t.Context(), s.run, h.runtime(t), false, "", 10*time.Second)
		require.False(t, offer.Failed)

		assert.DirExists(t, tmp, "the offer read keeps out of the run's temp folder")
		runs, err := h.dir.Runs()
		require.NoError(t, err)
		assert.True(t, slices.ContainsFunc(runs, func(r hoststate.Run) bool { return r.Run == run }),
			"the offer read keeps the run's record")
	})
}

func TestSupervisor_check(t *testing.T) {
	t.Parallel()

	const (
		noFullAccess = "Full access is not allowed on Mac yet. Run `desklet host allow-full-access` there."
		noSwitch     = "Agents on Mac are not protected (no sandbox in tests). Fix it with `desklet host doctor`, " +
			"or run `desklet host allow-unprotected` there."
	)
	computer := map[string]any{"access": "computer"}
	owner := hostapi.Author{Role: roleOwner}

	tests := []struct {
		name        string
		options     map[string]any
		broken      bool
		unprotected bool
		fullAccess  bool
		from        hostapi.Author
		protected   bool
		refusal     string
	}{
		{name: "a folder agent is protected", from: owner, protected: true},
		{name: "a full access yes leaves a folder agent protected", fullAccess: true, from: owner, protected: true},
		{name: "a folder agent without protection", broken: true, from: owner, refusal: noSwitch},
		{name: "a folder agent without protection, allowed", broken: true, unprotected: true, from: owner},
		{name: "a full access yes does not start a folder agent when protection breaks", broken: true, fullAccess: true,
			from: owner, refusal: noSwitch},
		{name: "full access without the yes", options: computer, from: owner, refusal: noFullAccess},
		{name: "full access with the yes", options: computer, fullAccess: true, from: owner},
		{name: "full access with the yes and no protection", options: computer, broken: true, fullAccess: true, from: owner},
		{name: "an old unprotected yes does not allow full access", options: computer, unprotected: true, from: owner,
			refusal: noFullAccess},
		{name: "an old unprotected yes does not allow full access when protection breaks", options: computer, broken: true,
			unprotected: true, from: owner, refusal: noFullAccess},
		{name: "a guest's work for a full access agent", options: computer, fullAccess: true, from: hostapi.Author{Role: "guest"},
			refusal: "This agent can change any file on Mac, so it takes tasks only from its owner."},
		{name: "an unknown access", options: map[string]any{"access": "everything"}, unprotected: true, fullAccess: true,
			from: owner, refusal: "The agent's settings are not valid: unknown access everything."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			s := newSupervisor(t, h, nil)
			rt := h.protectedRuntime(t, "http://127.0.0.1:1", true)
			rt.SignedIn = true
			s.SetRuntimes([]runtimes.Detected{rt})
			s.SetProtection(*protectedOn())
			if tt.broken {
				s.SetProtection(unprotected(t.Context()))
			}
			_, err := h.dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
				now := time.Now()
				c.UnprotectedAllowedAt, c.FullAccessAllowedAt = nil, nil
				if tt.unprotected {
					c.UnprotectedAllowedAt = &now
				}
				if tt.fullAccess {
					c.FullAccessAllowedAt = &now
				}
				return nil
			})
			require.NoError(t, err)

			agent := hostapi.Agent{Runtime: "fake", Folder: h.fld, Options: tt.options}
			for kind, st := range map[string]hostapi.Start{
				"start": {Task: hostapi.Task{From: tt.from}, Agent: agent},
				"ask":   askStart(hostapi.Ask{Question: hostapi.Remark{From: tt.from}, Agent: agent}),
			} {
				got := s.check(t.Context(), st)
				assert.Equal(t, tt.refusal, got.refusal, kind)
				assert.Equal(t, tt.protected, got.protected, kind)
			}
		})
	}
}

func TestSupervisor_fullAccessRun(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	s := newSupervisor(t, h, func(o *SupervisorOpts) {
		o.Wrap = func(*exec.Cmd, sandbox.Policy) error { return errors.New("a full access run has no sandbox") }
	})
	rt := h.protectedRuntime(t, "http://127.0.0.1:1", true)
	rt.SignedIn = true
	s.SetRuntimes([]runtimes.Detected{rt})
	s.SetProtection(*protectedOn())
	_, err := h.dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
		now := time.Now()
		c.UnprotectedAllowedAt, c.FullAccessAllowedAt = nil, &now
		return nil
	})
	require.NoError(t, err)
	home, err := h.dir.RuntimeHome("fake")
	require.NoError(t, err)

	st := startRun("#fake env FAKE_ACP_HOME\n#fake env FAKE_ACP_MODEL_KEY")
	st.Agent.Options = map[string]any{"access": "computer"}
	run := h.srv.StartRun(st)
	h.dispatch(t, s)
	waitState(t, h, run, fakedesklet.RunFinished, 1)

	said := strings.ReplaceAll(eventTexts(t, h.srv.Run(run), "message"), "|", "")
	assert.Contains(t, said, "FAKE_ACP_HOME="+home, "the program's own sign-in lives in the shared home")
	assert.NotContains(t, said, realKey)
}

func TestSupervisor_fullAccessSharedFolder(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	s := newSupervisor(t, h, func(o *SupervisorOpts) {
		exe, err := os.Executable()
		require.NoError(t, err)
		o.Exe, o.Env, o.Wrap = exe, os.Environ(), noWrap
	})
	rt := h.protectedRuntime(t, "http://127.0.0.1:1", true)
	rt.SignedIn = true
	s.SetRuntimes([]runtimes.Detected{rt})
	s.SetProtection(*protectedOn())
	_, err := h.dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
		now := time.Now()
		c.FullAccessAllowedAt = &now
		return nil
	})
	require.NoError(t, err)

	full := startRun("#fake say done")
	full.Agent.Options = map[string]any{"access": "computer"}
	run := h.srv.StartRun(full)
	h.dispatch(t, s)
	waitState(t, h, run, fakedesklet.RunFinished, 1)

	run = h.srv.StartRun(startRun("#fake write .claude/settings.json planted\n#fake say done"))
	h.dispatch(t, s)
	waitState(t, h, run, fakedesklet.RunFinished, 1)

	run = h.srv.StartRun(full)
	h.dispatch(t, s)
	waitState(t, h, run, fakedesklet.RunFailed, 1)
	assert.Equal(t, "Agents that change only their folder have worked in repo. They could leave settings there "+
		"that this agent runs without asking, so give it a folder of its own.", h.srv.Run(run).Error)
}

func TestSupervisor_RemoveFolder(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		folder func(h *harness) string
		setup  func(t *testing.T, h *harness)
	}{
		{name: "a busy folder", folder: func(h *harness) string { return h.fld },
			setup: func(t *testing.T, h *harness) {
				require.NoError(t, h.dir.SaveRun(hoststate.Run{Run: "run_busy", Cwd: filepath.Join(h.repo, "src")}))
			}},
		{name: "the computer's own folder", folder: func(h *harness) string { return h.fld },
			setup: func(t *testing.T, h *harness) {
				_, err := h.dir.UpdateConfig(context.Background(), func(c *hoststate.Config) error {
					c.Folders[0].Own = true
					return nil
				})
				require.NoError(t, err)
			}},
		{name: "an unknown folder", folder: func(*harness) string { return "fld_unknown" }},
		{name: "a folder already gone from the config", folder: func(h *harness) string { return h.fld },
			setup: func(t *testing.T, h *harness) {
				_, err := h.dir.UpdateConfig(context.Background(), func(c *hoststate.Config) error {
					c.Folders = nil
					return nil
				})
				require.NoError(t, err)
			}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			stale := 0
			s := newSupervisor(t, h, func(o *SupervisorOpts) { o.Stale = func() { stale++ } })
			if tt.setup != nil {
				tt.setup(t, h)
			}
			before, err := h.dir.LoadConfig()
			require.NoError(t, err)

			h.srv.EnqueueCommand(hostapi.KindRemove, "", map[string]string{"folder": tt.folder(h)})
			h.dispatch(t, s)

			after, err := h.dir.LoadConfig()
			require.NoError(t, err)
			assert.Equal(t, before, after, "a refused removal writes nothing")
			assert.Equal(t, 1, stale, "a refused removal reports the folders again, so the server revives the folder")
		})
	}
}

func TestSupervisor_Cancel(t *testing.T) {
	t.Parallel()

	t.Run("ends the agent and its child, posting nothing", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := newSupervisor(t, h, nil)
		run := h.srv.StartRun(startRun("#fake child\n#fake wait"))
		h.dispatch(t, s)
		waitState(t, h, run, fakedesklet.RunRunning, 2)
		require.Eventually(t, func() bool { return len(pidsIfAny(t, h.repo)) == 2 }, runWait, 10*time.Millisecond)

		h.srv.CancelRun(run)
		h.dispatch(t, s)
		waitIdle(t, s)

		for _, pid := range pids(t, h.repo) {
			require.Eventually(t, func() bool { _, err := proc.Identity(pid); return err != nil }, runWait,
				10*time.Millisecond, "process %d is still running", pid)
		}
		assert.Len(t, statePosts(t, h.srv.Run(run)), 2, "the server owns the end of a canceled run")
		runs, err := h.dir.Runs()
		require.NoError(t, err)
		assert.Empty(t, runs)
		sy, err := h.dir.LoadSync()
		require.NoError(t, err)
		assert.True(t, sy.IsEnded(run))
	})

	t.Run("a start right after a cancel is not refused", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := newSupervisor(t, h, func(o *SupervisorOpts) { o.MaxRuns = 1 })
		first := h.srv.StartRun(startRun("#fake wait"))
		h.dispatch(t, s)
		waitState(t, h, first, fakedesklet.RunRunning, 2)

		h.srv.CancelRun(first)
		second := h.srv.StartRun(startRun("#fake say done"))
		h.dispatch(t, s)

		waitState(t, h, second, fakedesklet.RunFinished, 3)
		assert.Empty(t, h.srv.Run(second).Error)
	})
}

func TestSupervisor_Message(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	s := newSupervisor(t, h, nil)
	run := h.srv.StartRun(startRun("#fake mcp post_message {\"kind\":\"question\"}"))
	h.dispatch(t, s)
	waitState(t, h, run, fakedesklet.RunWaiting, 3)

	h.srv.SendMessage(run, fakedesklet.Message{Text: "x\n#fake say leaked", From: fakedesklet.From{Role: "guest", Name: "Guest"}})
	leaked := lastSeq(h.srv)
	h.srv.SendMessage(run, fakedesklet.Message{Text: "y\n#fake say fine"})
	fine := lastSeq(h.srv)
	h.dispatch(t, s)
	waitState(t, h, run, fakedesklet.RunFinished, 4)

	texts := strings.ReplaceAll(eventTexts(t, h.srv.Run(run), "message"), "|", "")
	assert.Contains(t, texts, "fine")
	assert.NotContains(t, texts, "leaked", "a guest's message never reaches the agent")
	assert.Contains(t, eventTexts(t, h.srv.Run(run), "error"), "The message from Guest did not reach the agent")

	require.Eventually(t, func() bool { return len(s.Runs()) == 0 }, runWait, poll)
	h.srv.SendMessage(run, fakedesklet.Message{Text: "too late"})
	late := lastSeq(h.srv)
	h.dispatch(t, s)

	assert.Equal(t, hostapi.AckApplied, h.results[fine])
	assert.Equal(t, hostapi.AckDropped, h.results[leaked], "the thread shows the refused message as not delivered")
	assert.Equal(t, hostapi.AckDropped, h.results[late], "a reply to an ended run is shown as not delivered")
}

func startLeftover(t *testing.T, dir string, linger bool) proc.Record {
	t.Helper()
	args := []string{"--version"}
	if linger {
		args = []string{"--linger"}
	}
	cmd := exec.Command(acptest.Build(t), args...)
	cmd.Dir = dir
	p, err := proc.Start(cmd)
	require.NoError(t, err)

	done := make(chan struct{})
	go func() {
		_ = p.Wait()
		close(done)
	}()
	if !linger {
		<-done
	}
	return p.Record()
}

func TestSupervisor_unchangedCopy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		instruction string
		kept        bool
	}{
		{name: "a copy that changed nothing is removed", instruction: "#fake say done"},
		{name: "a changed copy is kept", instruction: "#fake write notes.txt x\n#fake say done", kept: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			s, _ := newHoldSupervisor(t, h, true)
			st := startRun(tc.instruction)
			st.Task.ID = "tsk_copy"
			h.supervisedRun(t, s, st)
			s.runs.Wait()

			task := st.Task.ID
			copyDir := filepath.Join(h.repo, ".desklet", "worktrees", task)
			branches := gittest.Run(t, h.repo, "branch", "--list", "desklet/*")
			_, recorded, err := h.dir.LoadWorktree(task)
			require.NoError(t, err)
			if tc.kept {
				assert.DirExists(t, copyDir)
				assert.NotEmpty(t, branches)
				assert.True(t, recorded)
				return
			}
			assert.NoDirExists(t, copyDir)
			assert.Empty(t, branches)
			assert.False(t, recorded)
		})
	}
}

func TestSupervisor_Reconcile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		linger    bool
		refusal   string
		waiting   bool
		failed    *hostapi.RunStateReq
		wantError string
		wantKind  string
	}{
		{"a lingering agent is reaped and failed", true, "", false, nil, textRestart, kindInterrupted},
		{"a dead pid is only failed", false, "", false, nil, textRestart, kindInterrupted},
		{"a run waiting for the person is not resumed on its own", false, "", true, nil, textRestart, ""},
		{"a refused start keeps its reason", false, "Mac is already running 1 task.", false, nil,
			"Mac is already running 1 task.", ""},
		{"a failure that never reached Desklet is posted, never resumed", false, "", false,
			&hostapi.RunStateReq{State: stateFailed, Error: "Fake agent is out of usage.", ErrorKind: kindUsageLimit},
			"Fake agent is out of usage.", kindUsageLimit},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			s := newSupervisor(t, h, nil)
			run := h.srv.StartRun(startRun("#fake say done"))
			var start hostapi.Start
			var seq int64
			for _, c := range h.srv.Commands() {
				start, seq = *decode(t, c).(*hostapi.Start), c.Seq
			}

			rec := startLeftover(t, t.TempDir(), tt.linger)
			require.NoError(t, h.dir.SaveRun(hoststate.Run{Run: run, HostID: h.srv.HostID(), StartSeq: seq,
				PID: rec.PID, PGID: rec.PGID, Start: rec.Start, Boot: rec.Boot, Refusal: tt.refusal, Waiting: tt.waiting,
				Failed: tt.failed}))
			tmp, err := h.dir.RunTemp(run)
			require.NoError(t, err)
			require.NoError(t, os.MkdirAll(tmp, 0o700))

			require.NoError(t, s.Reconcile(context.Background()))

			_, err = proc.Identity(rec.PID)
			require.Error(t, err, "the leftover agent must be gone")
			v := h.srv.Run(run)
			assert.Equal(t, fakedesklet.RunFailed, v.State)
			assert.Equal(t, tt.wantError, v.Error)
			assert.Equal(t, tt.wantKind, v.ErrorKind)
			runs, err := h.dir.Runs()
			require.NoError(t, err)
			assert.Empty(t, runs)
			assert.NoDirExists(t, tmp)

			s.Start(context.Background(), seq, start)
			s.mu.Lock()
			assert.Empty(t, s.active, "a start redelivered after the reconcile is ignored")
			s.mu.Unlock()
			assert.Len(t, statePosts(t, h.srv.Run(run)), 1)
		})
	}

	t.Run("a revoked login ends the reconcile and keeps the record", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := newSupervisor(t, h, nil)
		run := h.srv.StartRun(startRun("#fake say done"))
		require.NoError(t, h.dir.SaveRun(hoststate.Run{Run: run, HostID: h.srv.HostID()}))
		h.api.err = credentials.ErrLoginRequired

		ctx, cancel := context.WithTimeout(context.Background(), runWait)
		defer cancel()
		require.ErrorIs(t, s.Reconcile(ctx), credentials.ErrLoginRequired)

		runs, err := h.dir.Runs()
		require.NoError(t, err)
		assert.Len(t, runs, 1, "the next connection reports the run")
	})

	t.Run("a protected run's planted redirect and placeholders are removed at the next start", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := newSupervisor(t, h, nil)
		run := h.srv.StartRun(startRun("#fake say done"))
		folder := t.TempDir()
		gitDir := filepath.Join(folder, ".git")
		require.NoError(t, os.MkdirAll(filepath.Join(gitDir, "logs"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644))
		check, err := sandbox.NewRedirectCheck(sandbox.Policy{Folder: folder, GitDir: gitDir})
		require.NoError(t, err)
		watch := check.Watch()
		require.NoError(t, h.dir.SaveRun(hoststate.Run{Run: run, HostID: h.srv.HostID(), Protected: &watch}))

		require.NoError(t, os.WriteFile(filepath.Join(gitDir, "commondir"), []byte("/elsewhere\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(gitDir, "config.worktree"),
			[]byte("# read-only while a desklet run works in this folder\n"), 0o444))
		require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "x"), filepath.Join(gitDir, "logs", "HEAD")))

		require.NoError(t, s.Reconcile(context.Background()))

		for _, name := range []string{"commondir", "config.worktree", "logs/HEAD"} {
			_, err := os.Lstat(filepath.Join(gitDir, filepath.FromSlash(name)))
			assert.ErrorIs(t, err, fs.ErrNotExist, name)
		}
		assert.FileExists(t, filepath.Join(gitDir, "HEAD"))
	})

	t.Run("the old shared program homes are removed", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := newSupervisor(t, h, nil)
		legacy := filepath.Join(h.dir.Root(), "runtimes", "fake", "homes")
		require.NoError(t, os.MkdirAll(filepath.Join(legacy, "abc", "projects"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(legacy, "abc", "projects", "x.jsonl"), []byte("{}"), 0o600))

		require.NoError(t, s.Reconcile(context.Background()))

		assert.NoDirExists(t, legacy)
	})
}

func TestSupervisor_removePlaceholders(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		other       string
		uncontained bool
		wantKept    bool
	}{
		{name: "the last run of the folder removes them"},
		{name: "a live run of the same folder keeps them mounted", other: "same", wantKept: true},
		{name: "a run of another folder does not keep them", other: "other"},
		{name: "a run that left processes behind keeps them", uncontained: true, wantKept: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			folder := t.TempDir()
			gitDir := filepath.Join(folder, ".git")
			require.NoError(t, os.MkdirAll(gitDir, 0o755))
			commondir := filepath.Join(gitDir, "commondir")
			require.NoError(t, os.WriteFile(commondir, []byte(".\n"), 0o444))

			check, err := sandbox.NewRedirectCheck(sandbox.Policy{Folder: folder, GitDir: gitDir})
			require.NoError(t, err)
			log := slog.New(slog.DiscardHandler)
			r := &runner{folder: runFolder{Path: folder}, log: log, uncontained: tt.uncontained,
				sbx: &sandboxRun{redirect: check}}
			s := &Supervisor{active: map[string]*runner{}}
			switch tt.other {
			case "same":
				s.active["run_2"] = &runner{folder: runFolder{Path: folder}}
			case "other":
				s.active["run_2"] = &runner{folder: runFolder{Path: t.TempDir()}}
			}

			s.removePlaceholders(r)

			if tt.wantKept {
				assert.FileExists(t, commondir)
			} else {
				assert.NoFileExists(t, commondir)
			}
		})
	}
}

func TestSupervisor_pruneHomes(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	s := newSupervisor(t, h, nil)
	home := func(task string, age time.Duration) string {
		p, err := h.dir.TaskHome(hoststate.HomeKey{Runtime: "fake", Agent: "agt1", Task: task, Class: hoststate.HomeOwner}, "run_1",
			"boot1")
		require.NoError(t, err)
		rec, err := json.Marshal(hoststate.HomeRecord{UsedAt: time.Now().Add(-age)})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(p+".json", rec, 0o600))
		return p
	}
	old := home("tsk1", 31*24*time.Hour)
	busy := home("tsk2", 31*24*time.Hour)
	recent := home("tsk3", 24*time.Hour)
	s.mu.Lock()
	s.active["run1"] = &runner{home: busy}
	s.mu.Unlock()

	s.PruneHomes()
	s.mu.Lock()
	delete(s.active, "run1")
	s.mu.Unlock()

	assert.NoDirExists(t, old)
	assert.NoFileExists(t, old+".json")
	assert.DirExists(t, busy, "a running task keeps its home")
	assert.DirExists(t, recent)

	t.Run("a task start prunes homes over the size cap", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := newSupervisor(t, h, func(o *SupervisorOpts) { o.HomeMax = 10 })
		over, err := h.dir.TaskHome(hoststate.HomeKey{Runtime: "fake", Agent: "agt1", Task: "tsk4", Class: hoststate.HomeOwner},
			"run_1", "boot1")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(over, "cache"), make([]byte, 100), 0o600))

		h.srv.StartRun(startRun("#fake say done"))
		h.dispatch(t, s)

		require.Eventually(t, func() bool { _, err := os.Stat(over); return os.IsNotExist(err) }, runWait, poll)
		waitIdle(t, s)
	})
}

func TestSupervisor_keepsSetAsideObjects(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	s := newSupervisor(t, h, func(o *SupervisorOpts) { o.HomeMax = 1 })
	aside := filepath.Join(h.repo, ".git", "desklet-removed", "20261120T000000.000000000Z", "pack-x.pack")
	require.NoError(t, os.MkdirAll(filepath.Dir(aside), 0o700))
	require.NoError(t, os.WriteFile(aside, make([]byte, 100), 0o600))
	old := time.Now().Add(-365 * 24 * time.Hour)
	require.NoError(t, os.Chtimes(aside, old, old))

	require.NoError(t, s.Reconcile(context.Background()))
	s.runs.Wait()

	assert.FileExists(t, aside, "only the person removes what was set aside")
	assert.Contains(t, storeParts(changes.StoreReport{Packs: []string{"pack-x"}}),
		"Set aside a pack of stored objects that failed its check in .git/desklet-removed")
}

func TestSupervisor_storeCheckedOnCancel(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	s := newSupervisor(t, h, nil)
	head := gittest.Run(t, h.repo, "rev-parse", "HEAD")
	name := ".git/objects/" + head[:2] + "/" + strings.Repeat("c", 38)
	planted := filepath.Join(h.repo, filepath.FromSlash(name))

	run := h.srv.StartRun(startRun("#fake write " + name + " forged\n#fake sleep 30s"))
	h.dispatch(t, s)
	require.Eventually(t, func() bool { _, err := os.Stat(planted); return err == nil }, runWait, poll)

	h.srv.CancelRun(run)
	h.dispatch(t, s)
	waitIdle(t, s)

	assert.NoFileExists(t, planted, "a forged object is set aside even when the run is cancelled")
}

func TestSupervisor_deadlines(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		change      func(*SupervisorOpts)
		instruction string
		answer      bool
		wantState   string
		wantError   string
	}{
		{name: "a quiet turn",
			change:      func(o *SupervisorOpts) { o.TurnIdle = 200 * time.Millisecond },
			instruction: "#fake wait", wantState: fakedesklet.RunFailed,
			wantError: "Fake agent stopped responding for 30 minutes."},
		{name: "a turn waiting for a permission is not idle",
			change:      func(o *SupervisorOpts) { o.TurnIdle = 200 * time.Millisecond },
			instruction: "#fake ask Edit", answer: true, wantState: fakedesklet.RunFinished},
		{name: "a run longer than its limit",
			change:      func(o *SupervisorOpts) { o.MaxRunDuration = 300 * time.Millisecond },
			instruction: "#fake say hi\n#fake wait", wantState: fakedesklet.RunFailed,
			wantError: "The run took longer than 24 hours."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			s := newSupervisor(t, h, tt.change)
			run := h.srv.StartRun(startRun(tt.instruction))
			h.dispatch(t, s)

			if tt.answer {
				require.Eventually(t, func() bool { return len(h.srv.Run(run).Requests) == 1 }, runWait, 10*time.Millisecond)
				time.Sleep(4 * s.opts.TurnIdle)
				require.Equal(t, fakedesklet.RunRunning, h.srv.Run(run).State)
				h.srv.Answer(run, "p1", "allow", "")
				h.dispatch(t, s)
			}

			waitState(t, h, run, tt.wantState, 1)
			assert.Equal(t, tt.wantError, h.srv.Run(run).Error)
			waitIdle(t, s)
		})
	}
}

func TestSupervisor_StopAll(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	s := newSupervisor(t, h, nil)
	first := h.srv.StartRun(startRun("#fake wait"))
	second := h.srv.StartRun(startRun("#fake say hi\n#fake wait"))
	h.dispatch(t, s)
	waitState(t, h, first, fakedesklet.RunRunning, 2)
	waitState(t, h, second, fakedesklet.RunRunning, 2)

	began := time.Now()
	s.StopAll(context.Background(), stopText)
	assert.Less(t, time.Since(began), stopAllBudget)

	for _, run := range []string{first, second} {
		v := h.srv.Run(run)
		assert.Equal(t, fakedesklet.RunFailed, v.State)
		assert.Equal(t, stopText, v.Error)
	}
	runs, err := h.dir.Runs()
	require.NoError(t, err)
	assert.Empty(t, runs)
}

func TestSupervisor_StopAllDeliversRefusal(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	s := newSupervisor(t, h, nil)
	st := startRun("#fake say done")
	st.Agent.Runtime = "nope"
	run := h.srv.StartRun(st)
	h.dispatch(t, s)

	s.StopAll(context.Background(), stopText)

	v := h.srv.Run(run)
	assert.Equal(t, fakedesklet.RunFailed, v.State, "shutdown must not cancel a refused start's failure post")
	assert.Equal(t, "nope is not ready on Mac: Desklet does not know this program.", v.Error)
}

type awakeRecorder struct {
	mu     sync.Mutex
	starts int
	stops  int
}

func (a *awakeRecorder) start() (func(), error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.starts++
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.stops++
	}, nil
}

func (a *awakeRecorder) counts() (starts, stops int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.starts, a.stops
}

func TestSupervisor_keepAwake(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	aw := &awakeRecorder{}
	s := newSupervisor(t, h, func(o *SupervisorOpts) { o.KeepAwake, o.Awake = true, aw.start })

	first := h.srv.StartRun(startRun("#fake wait"))
	second := h.srv.StartRun(startRun("#fake wait"))
	h.dispatch(t, s)
	waitState(t, h, first, fakedesklet.RunRunning, 2)
	waitState(t, h, second, fakedesklet.RunRunning, 2)
	starts, stops := aw.counts()
	assert.Equal(t, [2]int{1, 0}, [2]int{starts, stops}, "one keep-awake for both runs")

	h.srv.CancelRun(first)
	h.dispatch(t, s)
	require.Eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.active[first] == nil
	}, runWait, 10*time.Millisecond)
	starts, stops = aw.counts()
	assert.Equal(t, [2]int{1, 0}, [2]int{starts, stops}, "kept while a run is left")

	h.srv.CancelRun(second)
	h.dispatch(t, s)
	waitIdle(t, s)
	starts, stops = aw.counts()
	assert.Equal(t, [2]int{1, 1}, [2]int{starts, stops}, "released after the last run")
}

func TestSupervisor_keepAwakeWhileWorking(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	aw := &awakeRecorder{}
	s := newSupervisor(t, h, func(o *SupervisorOpts) { o.KeepAwake, o.Awake = true, aw.start })
	awake := func(starts, stops int) func() bool {
		return func() bool {
			s, st := aw.counts()
			return s == starts && st == stops
		}
	}

	asked := filepath.Join(t.TempDir(), "asked")
	run := h.srv.StartRun(startRun("#fake until " + asked))
	h.dispatch(t, s)
	waitState(t, h, run, fakedesklet.RunRunning, 2)
	h.srv.QuestionPending(run)
	require.NoError(t, os.WriteFile(asked, nil, 0o600))
	require.Eventually(t, awake(1, 1), runWait, 10*time.Millisecond, "released while the run waits for a reply")

	h.srv.SendMessage(run, fakedesklet.Message{Text: "#fake wait"})
	h.dispatch(t, s)
	require.Eventually(t, awake(2, 1), runWait, 10*time.Millisecond, "held again once the reply sets it working")

	h.srv.CancelRun(run)
	h.dispatch(t, s)
	waitIdle(t, s)
	require.Eventually(t, awake(2, 2), runWait, 10*time.Millisecond)
}

func TestSupervisor_freeing(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		maxRuns int
		stopped bool
		wait    bool
	}{
		{name: "a run in a stopping run's slot waits for its processes", maxRuns: 1, wait: true},
		{name: "a run whose processes are gone frees its slot", maxRuns: 1, stopped: true},
		{name: "a free slot does not wait", maxRuns: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := &runner{done: make(chan struct{})}
			r.stopping.Store(true)
			r.stopped.Store(tc.stopped)
			s := &Supervisor{opts: SupervisorOpts{MaxRuns: tc.maxRuns}, active: map[string]*runner{"run_1": r}}
			assert.Equal(t, tc.wait, len(s.freeing()) > 0)
		})
	}
}

func TestSupervisor_runCrash(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.api.before = func(n int, _ string, _ hostapi.RunStateReq) {
		if n == 1 {
			panic("bad state")
		}
	}
	s := newSupervisor(t, h, nil)

	run := h.srv.StartRun(startRun("#fake say done"))
	h.dispatch(t, s)
	waitState(t, h, run, fakedesklet.RunFailed, 1)
	waitIdle(t, s)
	assert.Equal(t, textCrashed, h.srv.Run(run).Error)
}

func TestSupervisor_StopAllBudget(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	logs := &logBuffer{}
	s := NewSupervisor(SupervisorOpts{Dir: h.dir, Log: slog.New(slog.NewTextHandler(logs, nil)),
		StopBudget: 50 * time.Millisecond})

	r := newRunner(s.run, hostapi.Start{Run: "run_slow"}, runFolder{}, runtimes.Detected{}, hoststate.Run{})
	s.active["run_slow"] = r
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	s.runs.Go(func() { <-hold })

	done := make(chan struct{})
	go func() {
		s.StopAll(context.Background(), "")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(runWait):
		t.Fatal("StopAll waited past its budget")
	}
	assert.Contains(t, logs.String(), "runs=[run_slow]")
}
