package host

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/folders/gittest"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
	"github.com/desklet-io/desklet/internal/sandbox"
)

func (h *harness) ask(t *testing.T, about string, q fakedesklet.Remark, flags ...string) (r *runner, run string) {
	t.Helper()
	run = h.srv.AddAsk(about, q)

	var a hostapi.Ask
	for _, c := range h.srv.Commands() {
		if c.Kind == hostapi.KindAsk && c.Run == run {
			require.NoError(t, json.Unmarshal(c.Payload, &a))
		}
	}
	require.Equal(t, run, a.Run)
	if h.askSession != "" {
		a.Resume.Session = h.askSession
	}

	rt := h.rt
	if rt == nil || len(flags) > 0 {
		d := h.runtime(t, flags...)
		rt = &d
	}
	r = newAskRunner(h.opts, a, runFolder{Path: h.repo, Label: "repo", Git: h.git}, *rt,
		hoststate.Run{Run: run, Task: a.Task.ID, Agent: a.Agent.ID, Folder: a.Agent.Folder, Runtime: "fake"})
	r.protected = h.protected
	go r.run(context.Background())
	t.Cleanup(func() { waitRun(t, r) })
	return r, run
}

func (h *harness) finishedRun(t *testing.T) string {
	t.Helper()
	r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Work", Instruction: "#fake say done"}}, false)
	waitRun(t, r)
	require.Equal(t, fakedesklet.RunFinished, h.srv.Run(run).State, h.srv.Run(run).Error)
	return run
}

func lastRecord(t *testing.T, dir string) string {
	t.Helper()
	records := readRecords(t, dir)
	require.NotEmpty(t, records)
	return records[len(records)-1]
}

func question(text string) fakedesklet.Remark {
	return fakedesklet.Remark{Text: text, From: fakedesklet.From{Role: "owner", Name: "Sam"},
		Anchor: json.RawMessage(`{"type":"lines","path":"app/plan.go","side":"new","start":3,"end":4,"quote":"func plan()"}`)}
}

func TestRunner_ask(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		text       string
		session    string
		flags      []string
		wantError  string
		wantAnswer string
	}{
		{name: "answers from the same session", text: "Why?\n#fake say Because it is shorter.",
			wantAnswer: "Because it is shorter."},
		{name: "a session it cannot reopen fails", text: "Why?", flags: []string{"--no-resume", "--no-load"},
			wantError: "Could not reopen the agent's session for this question."},
		{name: "a session id it cannot use fails", text: "Why?", session: "../x",
			wantError: "Could not reopen the agent's session for this question."},
		{name: "an empty answer fails", text: "Why?\n#fake think nothing to say", wantError: "No answer came back."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			records := h.record(t)
			about := h.finishedRun(t)
			h.askSession = tc.session

			r, run := h.ask(t, about, question(tc.text), tc.flags...)
			waitRun(t, r)

			v := h.srv.Run(run)
			assert.Equal(t, tc.wantError, v.Error)
			if tc.wantError != "" {
				assert.Equal(t, fakedesklet.RunFailed, v.State)
				return
			}
			require.Equal(t, fakedesklet.RunFinished, v.State)
			assert.Equal(t, tc.wantAnswer, v.Answer)

			rec := lastRecord(t, records)
			assert.True(t, strings.HasPrefix(rec, "call: resume\nmode: plan\n"), rec)
			assert.Contains(t, rec, `The person reviewing your work on "Work" (attempt 1) has a question.`)
			assert.Contains(t, rec, "\"Sam\" (owner) asks about lines 3–4 of app/plan.go (after your change):\n  > func plan()\n  Why?")
		})
	}
}

func TestRunner_askModelAndEffort(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	records := h.record(t)
	r, about := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Work", Instruction: "#fake say done"},
		Agent: fakedesklet.StartAgent{Options: map[string]any{"model": "smart", "effort": "high"}}}, false)
	waitRun(t, r)

	r, run := h.ask(t, about, question("Why?\n#fake say Because."))
	waitRun(t, r)

	require.Equal(t, fakedesklet.RunFinished, h.srv.Run(run).State, h.srv.Run(run).Error)
	assert.True(t, strings.HasPrefix(lastRecord(t, records), "call: resume\nmode: plan\nset: model=smart effort=high\n"),
		"the question runs on the agent's model and effort")
}

func TestRunner_askDeniedPermission(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	about := h.finishedRun(t)

	r, run := h.ask(t, about, question("Why?\n#fake ask Edit app/plan.go\n#fake say Because."))
	waitRun(t, r)

	v := h.srv.Run(run)
	require.Equal(t, fakedesklet.RunFinished, v.State, v.Error)
	assert.NotContains(t, routes(v), "requests", "a question never asks the person for a permission")
	assert.Equal(t, "Denied Edit app/plan.go: a question cannot change anything.|", eventTexts(t, v, "error"))
}

func TestRunner_askChangedFiles(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("é", maxAnswer)
	h := newHarness(t)
	about := h.finishedRun(t)

	r, run := h.ask(t, about, question("Why?\n#fake write notes.txt x\n#fake say "+long))
	waitRun(t, r)

	v := h.srv.Run(run)
	require.Equal(t, fakedesklet.RunFinished, v.State, v.Error)
	assert.LessOrEqual(t, len(v.Answer), maxAnswer)
	assert.True(t, strings.HasSuffix(v.Answer, "Note from Desklet: the agent changed files while answering: notes.txt. "+
		"These changes are not part of the work you reviewed."), "the note survives the cut")
}

func TestRunner_askProtected(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var wrapped int
	wrap := func(*exec.Cmd, sandbox.Policy) error {
		mu.Lock()
		defer mu.Unlock()
		wrapped++
		return nil
	}

	h := newHarness(t)
	h.useSandbox(t, wrap)
	rt := h.protectedRuntime(t, newVendor(t).URL, true)
	rt.Launch = append(slices.Clone(rt.Launch), "-home-sessions")
	h.rt, h.protected = &rt, true
	st := fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Work", Instruction: "#fake say done",
		From: fakedesklet.From{Role: "guest", Name: "Bob"}}}
	r, about := h.start(t, st, false)
	waitRun(t, r)
	require.Equal(t, fakedesklet.RunFinished, h.srv.Run(about).State, h.srv.Run(about).Error)

	r, run := h.ask(t, about, question("Why?\n#fake say Because."))
	waitRun(t, r)

	v := h.srv.Run(run)
	require.Equal(t, fakedesklet.RunFinished, v.State, v.Error)
	assert.Equal(t, "Because.", v.Answer, "the owner's question reopens the guest task's session in its home")
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 2, wrapped, "the question runs inside the same protection as the work")
}

func TestRunner_askAfterBypass(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		askMode     string
		defaultMode string
		wantMode    string
		wantError   string
	}{
		{name: "the ask mode is set", askMode: "plan", defaultMode: "default", wantMode: "plan"},
		{name: "a refused ask mode falls back to the default mode", askMode: "review", defaultMode: "default",
			wantMode: "default"},
		{name: "both refused fails the question", askMode: "review", defaultMode: "careful",
			wantError: "Fake agent could not switch to the mode careful: it is not offered."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.useSandbox(t, noWrap)
			rt := h.protectedRuntime(t, newVendor(t).URL, true)
			rt.Spec.DefaultMode = "default"
			rt.Spec.ProtectedModes = []string{"bypassPermissions"}
			rt.Launch = append(slices.Clone(rt.Launch), "--bypass")
			h.rt, h.protected = &rt, true

			r, about := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Work", Instruction: "#fake say done"},
				Agent: fakedesklet.StartAgent{Options: map[string]any{"mode": "bypassPermissions"}}}, false)
			waitRun(t, r)
			session := h.srv.Run(about).SessionID
			modeFile := filepath.Join(h.repo, ".fakeacp", "mode-"+session)
			mode, err := os.ReadFile(modeFile)
			require.NoError(t, err)
			require.Equal(t, "bypassPermissions", string(mode))

			ask := rt
			ask.Spec.AskMode, ask.Spec.DefaultMode = tc.askMode, tc.defaultMode
			h.rt = &ask
			r, run := h.ask(t, about, question("Why?\n#fake say Because."))
			waitRun(t, r)

			v := h.srv.Run(run)
			assert.Equal(t, tc.wantError, v.Error)
			if tc.wantError != "" {
				return
			}
			require.Equal(t, fakedesklet.RunFinished, v.State)
			mode, err = os.ReadFile(modeFile)
			require.NoError(t, err)
			assert.Equal(t, tc.wantMode, string(mode), "a question never runs in the session's bypass")
		})
	}
}

type holdGateway struct {
	runGateway
	mu   sync.Mutex
	hold map[string]chan struct{}
}

func (g *holdGateway) Remove(run string) {
	g.mu.Lock()
	hold := g.hold[run]
	g.mu.Unlock()
	if hold != nil {
		<-hold
	}
	g.runGateway.Remove(run)
}

func (g *holdGateway) holdRemove(run string, hold chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hold[run] = hold
}

func waitsFor(s *Supervisor, waiter, run string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, r := s.active[waiter], s.active[run]
	if w == nil || r == nil || w.after == nil {
		return false
	}
	select {
	case <-w.after:
		return false
	default:
		return true
	}
}

func newHoldSupervisor(t *testing.T, h *harness, worktrees bool) (*Supervisor, *holdGateway) {
	t.Helper()
	gw := &holdGateway{runGateway: h.gw, hold: map[string]chan struct{}{}}
	s := newSupervisor(t, h, func(o *SupervisorOpts) { o.Gateway = gw })
	if worktrees {
		_, err := h.dir.UpdateConfig(context.Background(), func(c *hoststate.Config) error {
			c.Folders[0].InPlace = false
			return nil
		})
		require.NoError(t, err)
	}
	return s, gw
}

func (h *harness) supervisedRun(t *testing.T, s *Supervisor, st fakedesklet.StartRun) string {
	t.Helper()
	run := h.srv.StartRun(st)
	h.dispatch(t, s)
	waitState(t, h, run, fakedesklet.RunFinished, 3)
	waitIdle(t, s)
	return run
}

func TestRunner_askStore(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	about := h.finishedRun(t)
	objects := filepath.Join(h.repo, ".git", "objects")
	fan := ""
	for i := range 256 {
		name := fmt.Sprintf("%02x", i)
		if _, err := os.Lstat(filepath.Join(objects, name)); os.IsNotExist(err) {
			fan = name
			break
		}
	}
	require.NotEmpty(t, fan)

	r, run := h.ask(t, about, question("Why?\n#fake link . .git/objects/"+fan+"\n#fake say Because."))
	waitRun(t, r)

	v := h.srv.Run(run)
	require.Equal(t, fakedesklet.RunFinished, v.State, v.Error)
	assert.Contains(t, v.Answer, "\n\nNote from Desklet: ")
	_, err := os.Lstat(filepath.Join(objects, fan))
	assert.ErrorIs(t, err, os.ErrNotExist, "a question's writes to the object store are checked like a work run's")
}

func TestSupervisor_Ask(t *testing.T) {
	t.Parallel()

	t.Run("a guest cannot reopen a session only the owner wrote to", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := newSupervisor(t, h, func(o *SupervisorOpts) {
			o.Exe, _ = os.Executable()
			o.Wrap = noWrap
		})
		s.SetProtection(*protectedOn())
		rt := h.protectedRuntime(t, newVendor(t).URL, true)
		rt.Launch = append(slices.Clone(rt.Launch), "-home-sessions")
		s.SetRuntimes([]runtimes.Detected{rt})
		about := h.supervisedRun(t, s, startRun("#fake say done"))

		q := question("Why?\n#fake say Because.")
		q.From = fakedesklet.From{Role: "guest", Name: "Bob"}
		run := h.srv.AddAsk(about, q)
		h.dispatch(t, s)
		waitState(t, h, run, fakedesklet.RunFailed, 1)
		assert.Equal(t, textNoReopen, h.srv.Run(run).Error)
	})

	t.Run("answers in the task's copy", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s, _ := newHoldSupervisor(t, h, true)
		about := h.supervisedRun(t, s, startRun("#fake say done"))

		run := h.srv.AddAsk(about, question("Where?\n#fake pwd"))
		h.dispatch(t, s)
		waitState(t, h, run, fakedesklet.RunFinished, 2)

		copyDir := filepath.Join(h.repo, ".desklet", "worktrees")
		assert.Contains(t, h.srv.Run(run).Answer, copyDir)
	})

	t.Run("a copy rebuilt for a question starts from the task's branch", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s, _ := newHoldSupervisor(t, h, true)
		gittest.Run(t, h.repo, "branch", "feature")
		st := startRun("#fake say done")
		st.Task.ID, st.Task.StartBranch = "tsk_branch", "feature"
		about := h.supervisedRun(t, s, st)
		s.runs.Wait()
		gittest.Run(t, h.repo, "checkout", "-q", "feature")
		tip := gittest.Commit(t, h.repo, "moved on")
		gittest.Run(t, h.repo, "checkout", "-q", "master")

		run := h.srv.AddAsk(about, question("Where?\n#fake say here"))
		h.dispatch(t, s)
		waitState(t, h, run, fakedesklet.RunFinished, 2)

		w, ok, err := h.dir.LoadWorktree(st.Task.ID)
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, tip, w.Base.Commit, "a fresh copy takes the branch's current tip")
		assert.Equal(t, "feature", w.BaseBranch)
	})

	t.Run("fails when the task's copy is gone", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s, _ := newHoldSupervisor(t, h, true)
		about := h.supervisedRun(t, s, startRun("#fake write notes.txt x\n#fake say done"))
		s.runs.Wait()
		entries, err := os.ReadDir(filepath.Join(h.repo, ".desklet", "worktrees"))
		require.NoError(t, err)
		for _, e := range entries {
			require.NoError(t, os.RemoveAll(filepath.Join(h.repo, ".desklet", "worktrees", e.Name())))
		}

		run := h.srv.AddAsk(about, question("Why?"))
		h.dispatch(t, s)
		waitState(t, h, run, fakedesklet.RunFailed, 1)
		assert.Equal(t, "This task's changes are no longer on Mac.", h.srv.Run(run).Error)
	})

	t.Run("waits for the work run that is still stopping", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s, gw := newHoldSupervisor(t, h, false)
		hold := make(chan struct{})
		var held sync.Once
		h.api.before = func(_ int, run string, req hostapi.RunStateReq) {
			if req.State == stateFinished {
				held.Do(func() { gw.holdRemove(run, hold) })
			}
		}
		about := h.srv.StartRun(startRun("#fake say done"))
		h.dispatch(t, s)
		waitState(t, h, about, fakedesklet.RunFinished, 3)
		require.Eventually(t, func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			r := s.active[about]
			return r != nil && r.stopping.Load()
		}, runWait, 10*time.Millisecond)

		run := h.srv.AddAsk(about, question("Why?\n#fake say Because."))
		h.dispatch(t, s)
		assert.Eventually(t, func() bool { return waitsFor(s, run, about) }, runWait, 10*time.Millisecond,
			"the question waits for the work process instead of failing")
		close(hold)

		waitState(t, h, run, fakedesklet.RunFinished, 2)
		assert.Equal(t, "Because.", h.srv.Run(run).Answer)
	})

	t.Run("a question waits for the earlier question on the same session", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s, _ := newHoldSupervisor(t, h, false)
		about := h.supervisedRun(t, s, startRun("#fake say done"))

		first := h.srv.AddAsk(about, question("Why?\n#fake wait"))
		h.dispatch(t, s)
		second := h.srv.AddAsk(about, question("How?\n#fake say Like this."))
		h.dispatch(t, s)
		assert.Eventually(t, func() bool { return waitsFor(s, second, first) }, runWait, 10*time.Millisecond,
			"one process at a time on a session")

		h.srv.CancelRun(first)
		h.dispatch(t, s)
		waitState(t, h, second, fakedesklet.RunFinished, 2)
		assert.Equal(t, "Like this.", h.srv.Run(second).Answer)
	})

	t.Run("a start on the same session waits for the canceled question", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		records := h.record(t)
		s, gw := newHoldSupervisor(t, h, false)
		about := h.supervisedRun(t, s, startRun("#fake say done"))

		run := h.srv.AddAsk(about, question("Why?\n#fake wait"))
		h.dispatch(t, s)
		require.Eventually(t, func() bool { return strings.Contains(lastRecord(t, records), "#fake wait") }, runWait,
			10*time.Millisecond)

		hold := make(chan struct{})
		gw.holdRemove(run, hold)
		h.srv.CancelRun(run)
		next := h.srv.StartRun(fakedesklet.StartRun{Task: fakedesklet.StartTask{ID: taskOf(t, h, about), Title: "Work",
			Instruction: "#fake say again"}, Agent: fakedesklet.StartAgent{Runtime: "fake"},
			Resume: &fakedesklet.StartResume{Session: h.srv.Run(about).SessionID}})
		h.dispatch(t, s)
		assert.Eventually(t, func() bool { return waitsFor(s, next, run) }, runWait, 10*time.Millisecond,
			"one process at a time on a session")
		close(hold)

		waitState(t, h, next, fakedesklet.RunFinished, 3)
		rec := lastRecord(t, records)
		assert.True(t, strings.HasPrefix(rec, "call: resume\nmode: default\n"),
			"the start sets back the mode the question left: %s", rec)
	})

	t.Run("a copy that takes long does not hold up a following cancel", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s, gate := newGatedSupervisor(t, h)
		about := h.droppedCopyRun(t, s)
		other := h.srv.StartRun(startRun("#fake wait"))
		h.dispatch(t, s)
		waitState(t, h, other, fakedesklet.RunRunning, 1)
		gate.held.Store(true)

		run := h.srv.AddAsk(about, question("Why?\n#fake say Because."))
		h.srv.CancelRun(other)
		began := time.Now()
		h.dispatch(t, s)
		assert.Less(t, time.Since(began), runWait, "the copy is made off the sync loop")
		require.Eventually(t, func() bool { return gate.blocked.Load() == 1 }, runWait, 10*time.Millisecond)
		s.mu.Lock()
		active := s.active[other]
		s.mu.Unlock()
		handled := active != nil && active.stopping.Load() ||
			active == nil && h.srv.Run(other).State == fakedesklet.RunCanceled
		assert.True(t, handled, "the cancel behind the question is handled at once")

		gate.release()
		waitState(t, h, run, fakedesklet.RunFinished, 2)
		assert.Equal(t, "Because.", h.srv.Run(run).Answer)
	})

	t.Run("a repeated question while its copy is made starts one run", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s, gate := newGatedSupervisor(t, h)
		about := h.droppedCopyRun(t, s)
		gate.held.Store(true)

		run := h.srv.AddAsk(about, question("Why?\n#fake say Because."))
		seq, a := askCommand(t, h, run)
		s.Ask(t.Context(), seq, a)
		require.Eventually(t, func() bool { return gate.blocked.Load() == 1 }, runWait, 10*time.Millisecond)
		s.Ask(t.Context(), seq, a)

		gate.release()
		waitState(t, h, run, fakedesklet.RunFinished, 2)
		waitIdle(t, s)
		s.runs.Wait()
		assert.Len(t, statePosts(t, h.srv.Run(run)), 2, "one running and one finished, from one run")
	})
}

type snapshotGate struct {
	held    atomic.Bool
	blocked atomic.Int32
	open    chan struct{}
	once    sync.Once
}

func (g *snapshotGate) release() { g.once.Do(func() { close(g.open) }) }

func newGatedSupervisor(t *testing.T, h *harness) (*Supervisor, *snapshotGate) {
	t.Helper()
	g := &snapshotGate{open: make(chan struct{})}
	t.Cleanup(g.release)
	s := newSupervisor(t, h, func(o *SupervisorOpts) {
		o.Worktrees = copyWorktrees(h.dir)
		o.Worktrees.Snapshot = func(ctx context.Context, repo, store string) (*folders.Base, error) {
			if g.held.Load() {
				g.blocked.Add(1)
				<-g.open
			}
			return copyBase(ctx, repo, store)
		}
	})
	_, err := h.dir.UpdateConfig(t.Context(), func(c *hoststate.Config) error {
		c.Folders[0].InPlace = false
		return nil
	})
	require.NoError(t, err)
	return s, g
}

// the copy of a run that changed nothing is removed after the run leaves the active list
func (h *harness) droppedCopyRun(t *testing.T, s *Supervisor) string {
	t.Helper()
	run := h.supervisedRun(t, s, startRun("#fake say done"))
	task := taskOf(t, h, run)

	require.Eventually(t, func() bool {
		_, kept, err := h.dir.LoadWorktree(task)
		_, serr := os.Stat(filepath.Join(h.repo, ".desklet", "worktrees", task))
		return err == nil && !kept && os.IsNotExist(serr)
	}, runWait, 10*time.Millisecond)
	return run
}

func askCommand(t *testing.T, h *harness, run string) (int64, hostapi.Ask) {
	t.Helper()
	for _, c := range h.srv.Commands() {
		if c.Kind == hostapi.KindAsk && c.Run == run {
			h.delivered[c.Seq] = true
			var a hostapi.Ask
			require.NoError(t, json.Unmarshal(c.Payload, &a))
			return c.Seq, a
		}
	}
	t.Fatalf("no ask for %s", run)
	return 0, hostapi.Ask{}
}

func taskOf(t *testing.T, h *harness, run string) string {
	t.Helper()
	for _, c := range h.srv.Commands() {
		if c.Kind == hostapi.KindStart && c.Run == run {
			var st hostapi.Start
			require.NoError(t, json.Unmarshal(c.Payload, &st))
			return st.Task.ID
		}
	}
	t.Fatalf("no start for %s", run)
	return ""
}
