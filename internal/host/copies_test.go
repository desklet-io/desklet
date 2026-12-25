package host

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/folders/gittest"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
)

func waitCopy(t *testing.T, h *harness, run, state string) fakedesklet.CopyView {
	t.Helper()
	require.Eventually(t, func() bool { return h.srv.Run(run).Copy.State == state }, runWait, 10*time.Millisecond,
		"the copy of %s never reached %s: %+v", run, state, h.srv.Run(run).Copy)
	return h.srv.Run(run).Copy
}

func assertCopyGone(t *testing.T, h *harness, task string) {
	t.Helper()
	assert.NoDirExists(t, filepath.Join(h.repo, ".desklet", "worktrees", task))
	assert.Empty(t, gittest.Run(t, h.repo, "branch", "--list", "desklet/*"))
	_, recorded, err := h.dir.LoadWorktree(task)
	require.NoError(t, err)
	assert.False(t, recorded)
	require.Eventually(t, func() bool {
		list, err := h.dir.CopyActions()
		return err == nil && len(list) == 0
	}, runWait, 10*time.Millisecond, "the copy action is finished")
}

func changedRun(t *testing.T, h *harness, s *Supervisor) (run, task string) {
	t.Helper()
	st := startRun("#fake write notes.txt from the agent\n#fake say done")
	st.Task.ID = "tsk_copy"
	return h.supervisedRun(t, s, st), st.Task.ID
}

func TestSupervisor_CopyLeavesNoDeskletCommits(t *testing.T) {
	t.Parallel()

	for _, settle := range []string{fakedesklet.CopyApplied, fakedesklet.CopyDiscarded} {
		t.Run(settle, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			s, _ := newHoldSupervisor(t, h, true)
			gittest.Write(t, h.repo, map[string]string{"old.txt": "o\n"})
			head := gittest.Commit(t, h.repo, "old")
			gittest.Write(t, h.repo, map[string]string{"README.md": "mine\n", "draft.txt": "d\n"})
			require.NoError(t, os.Remove(filepath.Join(h.repo, "old.txt")))
			objects, refs := gittest.Objects(t, h.repo), gittest.Run(t, h.repo, "for-each-ref")

			run, task := changedRun(t, h, s)
			w, _, err := h.dir.LoadWorktree(task)
			require.NoError(t, err)
			assert.Equal(t, head, w.Start)
			assert.Equal(t, head+" commit\trefs/heads/"+w.Branch+"\n"+refs, gittest.Run(t, h.repo, "for-each-ref"),
				"the only new ref is the task branch at the person's own commit")
			assert.Equal(t, objects, gittest.Objects(t, h.repo), "the review adds no object to the repository")

			if settle == fakedesklet.CopyApplied {
				h.srv.ApplyCopy(run)
			} else {
				h.srv.DiscardCopy(run)
			}
			h.dispatch(t, s)
			res := waitCopy(t, h, run, settle)
			s.runs.Wait()

			assertCopyGone(t, h, task)
			assert.Equal(t, refs, gittest.Run(t, h.repo, "for-each-ref"))
			if settle == fakedesklet.CopyApplied {
				assert.True(t, res.Staged)
				objects = append(objects, gittest.Run(t, h.repo, "rev-parse", ":notes.txt")+"_blob")
				slices.Sort(objects)
			}
			assert.Equal(t, objects, gittest.Objects(t, h.repo), "only the agent's staged file enters the repository")
			assert.NoDirExists(t, filepath.Join(h.dir.Root(), "bases", task))
			assert.Equal(t, "mine\n", read(t, h.repo, "README.md"))
			assert.Equal(t, "d\n", read(t, h.repo, "draft.txt"))
			assert.NoFileExists(t, filepath.Join(h.repo, "old.txt"))
		})
	}
}

func TestSupervisor_Copy(t *testing.T) {
	t.Parallel()

	t.Run("apply lands the reviewed change uncommitted and removes the copy", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s, _ := newHoldSupervisor(t, h, true)
		gittest.Write(t, h.repo, map[string]string{"README.md": "mine\n"})
		head := gittest.Run(t, h.repo, "rev-parse", "HEAD")
		run, task := changedRun(t, h, s)

		h.srv.ApplyCopy(run)
		h.dispatch(t, s)
		waitCopy(t, h, run, fakedesklet.CopyApplied)
		s.runs.Wait()

		assert.Equal(t, "from the agent", read(t, h.repo, "notes.txt"))
		assert.Equal(t, "mine\n", read(t, h.repo, "README.md"))
		assert.Equal(t, head, gittest.Run(t, h.repo, "rev-parse", "HEAD"))
		assertCopyGone(t, h, task)
		stores, err := filepath.Glob(filepath.Join(h.dir.Root(), "tmp", "apply-*"))
		require.NoError(t, err)
		assert.Empty(t, stores)
	})

	t.Run("an apply the folder cannot take back keeps what the files held", func(t *testing.T) {
		t.Parallel()

		if os.Geteuid() == 0 || runtime.GOOS == "windows" {
			t.Skip("needs a folder mode that stops writes")
		}
		h := newHarness(t)
		s, _ := newHoldSupervisor(t, h, true)
		gittest.Write(t, h.repo, map[string]string{"ro/keep.txt": "mine\n"})
		st := startRun("#fake write ro/keep.txt from the agent\n#fake say done")
		st.Task.ID = "tsk_copy"
		run := h.supervisedRun(t, s, st)
		ro := filepath.Join(h.repo, "ro")
		require.NoError(t, os.Chmod(ro, 0o555))
		t.Cleanup(func() { _ = os.Chmod(ro, 0o755) })

		h.srv.ApplyCopy(run)
		h.dispatch(t, s)
		got := waitCopy(t, h, run, fakedesklet.CopyFailed)
		kept, _, ok := strings.Cut(strings.TrimPrefix(got.Error, "What the files held before is kept in "), ". ")
		require.True(t, ok, got.Error)
		assert.DirExists(t, kept)
	})

	t.Run("an apply that cannot read the task's base store leaves no scratch folder", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s, _ := newHoldSupervisor(t, h, true)
		gittest.Write(t, h.repo, map[string]string{"README.md": "mine\n"})
		run, task := changedRun(t, h, s)
		w, _, err := h.dir.LoadWorktree(task)
		require.NoError(t, err)
		require.NotEmpty(t, w.Start)
		bases := filepath.Join(h.dir.Root(), "bases", task)
		require.NoError(t, os.RemoveAll(bases))
		require.NoError(t, os.WriteFile(bases, nil, 0o600))

		h.srv.ApplyCopy(run)
		h.dispatch(t, s)
		waitCopy(t, h, run, fakedesklet.CopyFailed)
		s.runs.Wait()

		stores, err := filepath.Glob(filepath.Join(h.dir.Root(), "tmp", "apply-*"))
		require.NoError(t, err)
		assert.Empty(t, stores)
	})

	t.Run("discard removes the copy and leaves the folder", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s, _ := newHoldSupervisor(t, h, true)
		run, task := changedRun(t, h, s)

		h.srv.DiscardCopy(run)
		h.dispatch(t, s)
		waitCopy(t, h, run, fakedesklet.CopyDiscarded)
		s.runs.Wait()

		assert.NoFileExists(t, filepath.Join(h.repo, "notes.txt"))
		assertCopyGone(t, h, task)
	})

	t.Run("discard removes a copy left on the person's branch and keeps that branch", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s, _ := newHoldSupervisor(t, h, true)
		gittest.Run(t, h.repo, "branch", "feature")
		tip := gittest.Run(t, h.repo, "rev-parse", "feature")
		run, task := changedRun(t, h, s)
		w, _, err := h.dir.LoadWorktree(task)
		require.NoError(t, err)
		gittest.Run(t, w.Path, "checkout", "feature")

		h.srv.DiscardCopy(run)
		h.dispatch(t, s)
		waitCopy(t, h, run, fakedesklet.CopyDiscarded)
		s.runs.Wait()

		assertCopyGone(t, h, task)
		assert.Equal(t, tip, gittest.Run(t, h.repo, "rev-parse", "feature"))
		gittest.Run(t, h.repo, "checkout", "feature")
	})

	t.Run("a copy whose run left processes is never applied and is discarded only after a restart", func(t *testing.T) {
		t.Parallel()

		boot := startLeftover(t, t.TempDir(), false).Boot
		if boot == "" {
			t.Skip("no boot id on this platform")
		}
		h := newHarness(t)
		s, _ := newHoldSupervisor(t, h, true)
		run, task := changedRun(t, h, s)
		w, _, err := h.dir.LoadWorktree(task)
		require.NoError(t, err)
		w.Reviewed, w.LeftoverBoot = "", boot
		require.NoError(t, h.dir.SaveWorktree(task, w))

		h.srv.ApplyCopy(run)
		h.dispatch(t, s)
		assert.Equal(t, folders.TextUnavailable, waitCopy(t, h, run, fakedesklet.CopyFailed).Error)
		s.runs.Wait()
		assert.NoFileExists(t, filepath.Join(h.repo, "notes.txt"))

		h.srv.DiscardCopy(run)
		h.dispatch(t, s)
		assert.Equal(t, textRestartFirst, waitCopy(t, h, run, fakedesklet.CopyFailed).Error)
		s.runs.Wait()
		assert.DirExists(t, w.Path, "a removal racing a leftover process can wedge the file system")

		canary := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(canary, "keep.txt"), []byte("mine"), 0o600))
		require.NoError(t, os.Symlink(canary, filepath.Join(w.Path, "outside")))
		w.LeftoverBoot = "an earlier boot"
		require.NoError(t, h.dir.SaveWorktree(task, w))

		h.srv.DiscardCopy(run)
		h.dispatch(t, s)
		waitCopy(t, h, run, fakedesklet.CopyDiscarded)
		s.runs.Wait()
		assertCopyGone(t, h, task)
		assert.FileExists(t, filepath.Join(canary, "keep.txt"))
	})

	t.Run("discard of a copy that is already gone succeeds", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s, _ := newHoldSupervisor(t, h, true)
		run := h.srv.StartRun(startRun("#fake say done"))
		h.srv.DiscardCopy(run)
		for _, c := range h.srv.Commands() {
			if v, ok := decode(t, c).(*hostapi.CopyCommand); ok {
				s.Copy(*v)
			}
		}
		waitCopy(t, h, run, fakedesklet.CopyDiscarded)
	})

	t.Run("an apply while the task is busy fails and changes nothing", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s, _ := newHoldSupervisor(t, h, true)
		run, task := changedRun(t, h, s)
		s.mu.Lock()
		s.asking[task] = 1
		s.mu.Unlock()

		h.srv.ApplyCopy(run)
		h.dispatch(t, s)
		got := waitCopy(t, h, run, fakedesklet.CopyFailed)
		assert.Equal(t, textStillWorking, got.Error)
		assert.NoFileExists(t, filepath.Join(h.repo, "notes.txt"))
		assert.DirExists(t, filepath.Join(h.repo, ".desklet", "worktrees", task))
	})

	t.Run("an apply waits for an ended or canceled run or ask to stop its agent", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s, _ := newHoldSupervisor(t, h, true)
		run, task := changedRun(t, h, s)

		finished := &runner{done: make(chan struct{}), rec: hoststate.Run{Task: task}}
		finished.state.Store(stateFinished)
		canceledAsk := &runner{done: make(chan struct{}), ask: &hostapi.Ask{}, rec: hoststate.Run{Task: task}}
		canceledAsk.stopping.Store(true)
		answeredAsk := &runner{done: make(chan struct{}), ask: &hostapi.Ask{}, rec: hoststate.Run{Task: task}}
		answeredAsk.state.Store(stateFinished)
		endings := []struct {
			name   string
			ending *runner
		}{{"finished work run", finished}, {"answered ask", answeredAsk}, {"canceled ask", canceledAsk}}
		for _, e := range endings {
			t.Run(e.name, func(t *testing.T) {
				s.mu.Lock()
				s.active["run_ending"] = e.ending
				wait, busy := s.copyBusy(task)
				s.mu.Unlock()
				require.False(t, busy)
				var want <-chan struct{} = e.ending.done
				require.Equal(t, want, wait)
			})
		}

		h.srv.ApplyCopy(run)
		h.dispatch(t, s)
		close(canceledAsk.done)
		waitCopy(t, h, run, fakedesklet.CopyApplied)
		s.mu.Lock()
		delete(s.active, "run_ending")
		s.mu.Unlock()
		s.runs.Wait()

		assert.Equal(t, "from the agent", read(t, h.repo, "notes.txt"))
	})

	t.Run("an apply waits for the final state a run is still posting", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s, _ := newHoldSupervisor(t, h, true)
		_, task := changedRun(t, h, s)
		posting := &runner{done: make(chan struct{}), rec: hoststate.Run{Task: task}}
		posting.state.Store(stateRunning)
		posted := make(chan struct{})
		posting.ending.Store(&posted)

		s.mu.Lock()
		defer s.mu.Unlock()
		s.active["run_posting"] = posting
		wait, busy := s.copyBusy(task)
		require.False(t, busy)
		var want <-chan struct{} = posted
		require.Equal(t, want, wait)

		posting.ending.Store(nil)
		posting.state.Store(stateWaiting)
		_, busy = s.copyBusy(task)
		assert.True(t, busy, "a run the server kept going is still working")
		delete(s.active, "run_posting")
	})

	t.Run("a restart mid-apply finishes it", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s, _ := newHoldSupervisor(t, h, true)
		run, task := changedRun(t, h, s)
		h.srv.ApplyCopy(run)
		require.NoError(t, h.dir.SaveCopyAction(hoststate.CopyAction{Run: run, Task: task, Kind: hostapi.KindApply,
			Folder: h.repo}))

		again := newSupervisor(t, h, nil)
		require.NoError(t, again.Reconcile(context.Background()))
		waitCopy(t, h, run, fakedesklet.CopyApplied)
		again.runs.Wait()

		assert.Equal(t, "from the agent", read(t, h.repo, "notes.txt"))
		assertCopyGone(t, h, task)
	})

	t.Run("a new session waits for the apply an ended one still runs", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		first := newSupervisor(t, h, func(o *SupervisorOpts) { o.StopBudget = 10 * time.Millisecond })
		_, err := h.dir.UpdateConfig(context.Background(), func(c *hoststate.Config) error {
			c.Folders[0].InPlace = false
			return nil
		})
		require.NoError(t, err)
		run, task := changedRun(t, h, first)
		stores := func() []string {
			list, err := filepath.Glob(filepath.Join(h.dir.Root(), "tmp", "apply-*"))
			require.NoError(t, err)
			return list
		}

		unlock := h.opts.Worktrees.Lock(h.repo)
		h.srv.ApplyCopy(run)
		h.dispatch(t, first)
		require.Eventually(t, func() bool { return len(stores()) == 1 }, runWait, 10*time.Millisecond)
		first.StopAll(context.Background(), "")

		next := newSupervisor(t, h, nil)
		require.NoError(t, next.Reconcile(context.Background()))
		assert.Never(t, func() bool { return len(stores()) > 1 }, 200*time.Millisecond, 10*time.Millisecond,
			"a second apply on the same copy")
		unlock()

		waitCopy(t, h, run, fakedesklet.CopyApplied)
		next.runs.Wait()
		assert.Equal(t, "from the agent", read(t, h.repo, "notes.txt"))
		assertCopyGone(t, h, task)
	})

	t.Run("a result the server refuses is final", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := newSupervisor(t, h, nil)
		run := h.srv.StartRun(startRun("#fake say done"))
		require.NoError(t, h.dir.SaveCopyAction(hoststate.CopyAction{Run: run, Task: "tsk_x", Kind: hostapi.KindDiscard,
			State: copyDiscarded}))

		require.NoError(t, s.Reconcile(context.Background()))
		s.runs.Wait()
		assert.Empty(t, h.srv.Run(run).Copy.State, "the server had no copy question")
		list, err := h.dir.CopyActions()
		require.NoError(t, err)
		assert.Empty(t, list)
	})
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	require.NoError(t, err)
	return string(data)
}
