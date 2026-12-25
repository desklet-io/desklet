//go:build linux || darwin

package host

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/proc"
)

func loadRun(t *testing.T, dir *hoststate.Dir, run string) (hoststate.Run, bool) {
	t.Helper()
	runs, err := dir.Runs()
	require.NoError(t, err)
	for _, r := range runs {
		if r.Run == run {
			return r, true
		}
	}
	return hoststate.Run{}, false
}

func TestRunner_freezeSavesMembers(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	p, err := proc.StartWith(exec.Command("sleep", "30"), proc.StartOpts{Session: true})
	require.NoError(t, err)
	go p.Wait() //nolint:errcheck // reaps the process
	t.Cleanup(func() { _ = p.Stop(0) })

	r := &runner{opts: h.opts, proc: p, log: slog.New(slog.DiscardHandler), rec: hoststate.Run{Run: "run_frozen"}}
	require.True(t, r.freeze())
	rec, ok := loadRun(t, h.dir, "run_frozen")
	require.True(t, ok)
	assert.Contains(t, rec.Frozen, proc.Member{PID: p.Record().PID, Start: p.Record().Start},
		"a host that dies now leaves the next start what to kill")

	r.thaw()
	rec, ok = loadRun(t, h.dir, "run_frozen")
	require.True(t, ok)
	assert.Empty(t, rec.Frozen)
}

func TestRunner_markUncontained(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	r := &runner{opts: h.opts, events: &events{}, log: slog.New(slog.DiscardHandler), rec: hoststate.Run{Run: "run_stray"}}
	r.markUncontained()

	rec, ok := loadRun(t, h.dir, "run_stray")
	require.True(t, ok)
	assert.True(t, rec.Leftover, "a host that dies before cleanup still keeps the home marked at the next start")
}

func TestRunner_cleanupUncontained(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		uncontained bool
		stopped     bool
		kept        bool
		busy        bool
		broken      bool
	}{
		{name: "a run with processes left keeps its record and its home's mark", uncontained: true, stopped: true,
			kept: true, busy: true},
		{name: "a stopped run drops its record and frees its home", stopped: true},
		{name: "a run whose agent did not exit keeps its record and its home's mark", kept: true, busy: true},
		{name: "a stopped run whose home could not be freed keeps its record", stopped: true, broken: true, kept: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			rec := hoststate.Run{Run: "run_left", PID: 42}
			require.NoError(t, h.dir.SaveRun(rec))
			key := hoststate.HomeKey{Runtime: "fake", Agent: "agt1", Task: "tsk1", Class: hoststate.HomeOwner}
			home, err := h.dir.TaskHome(key, rec.Run, proc.BootID())
			require.NoError(t, err)
			if tc.broken {
				require.NoError(t, os.WriteFile(home+".json", []byte("{"), 0o600))
			}

			r := &runner{opts: h.opts, start: hostapi.Start{Run: rec.Run}, rec: rec, uncontained: tc.uncontained,
				taskHome: key, log: slog.New(slog.DiscardHandler)}
			r.stopped.Store(tc.stopped)
			r.cleanup()

			got, ok := loadRun(t, h.dir, rec.Run)
			assert.Equal(t, tc.kept, ok)
			assert.Equal(t, tc.kept, got.ReapOnly)
			assert.Equal(t, tc.uncontained, got.Leftover)
			if !tc.broken {
				assert.Equal(t, tc.busy, homeBusy(t, home)[rec.Run] != "")
			}
		})
	}
}

func homeBusy(t *testing.T, home string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(home + ".json")
	require.NoError(t, err)
	var rec hoststate.HomeRecord
	require.NoError(t, json.Unmarshal(data, &rec))
	return rec.Busy
}

func TestSupervisor_ReconcileReapOnly(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		leftover bool
	}{
		{name: "a reaped run frees its home and its caches go"},
		{name: "processes that escaped the run keep its home and caches until a restart", leftover: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			s := newSupervisor(t, h, nil)
			run := h.srv.StartRun(startRun("#fake say done"))

			ended := startLeftover(t, t.TempDir(), false)
			stray := startLeftover(t, t.TempDir(), true)
			require.NoError(t, unix.Kill(stray.PID, unix.SIGSTOP))
			require.NoError(t, h.dir.SaveRun(hoststate.Run{Run: run, HostID: h.srv.HostID(), PID: ended.PID,
				PGID: ended.PGID, Start: ended.Start, Boot: ended.Boot, ReapOnly: true, Leftover: tc.leftover,
				Task: "tsk_left", Agent: "agt1", Runtime: "fake", Frozen: []proc.Member{{PID: stray.PID, Start: stray.Start}}}))
			home, err := h.dir.TaskHome(hoststate.HomeKey{Runtime: "fake", Agent: "agt1", Task: "tsk_left",
				Class: hoststate.HomeShared}, run, proc.BootID())
			require.NoError(t, err)
			require.NoError(t, os.MkdirAll(filepath.Join(home, ".npm"), 0o700))

			require.NoError(t, s.Reconcile(context.Background()))
			s.runs.Wait()

			_, err = proc.Identity(stray.PID)
			require.Error(t, err, "a stopped process outside the run's group is killed")
			assert.Empty(t, h.srv.Run(run).Posts, "the run was reported when it ended")
			_, ok := loadRun(t, h.dir, run)
			assert.False(t, ok)
			assert.Equal(t, tc.leftover, homeBusy(t, home)[run] != "")
			if tc.leftover {
				assert.DirExists(t, filepath.Join(home, ".npm"))
			} else {
				assert.NoDirExists(t, filepath.Join(home, ".npm"))
			}
		})
	}
}

func TestSupervisor_ReconcileHomeRelease(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		process string
		broken  bool
		busy    bool
		kept    bool
	}{
		{name: "a run of an earlier host process frees its home", process: "proc_old"},
		{name: "a run of this process may still start its agent, so its record and home stay", process: "proc_now",
			busy: true, kept: true},
		{name: "a failed release keeps the record for the next start", process: "proc_old", broken: true, kept: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			s := newSupervisor(t, h, func(o *SupervisorOpts) { o.Process = "proc_now" })
			rec := hoststate.Run{Run: "run_home", HostID: h.srv.HostID(), Task: "tsk_home", Agent: "agt1",
				Runtime: "fake", Process: tc.process, ReapOnly: true}
			require.NoError(t, h.dir.SaveRun(rec))
			home, err := h.dir.TaskHome(hoststate.HomeKey{Runtime: "fake", Agent: "agt1", Task: "tsk_home",
				Class: hoststate.HomeOwner}, rec.Run, proc.BootID())
			require.NoError(t, err)
			if tc.broken {
				require.NoError(t, os.WriteFile(home+".json", []byte("{"), 0o600))
			}

			require.NoError(t, s.Reconcile(context.Background()))
			s.runs.Wait()

			_, ok := loadRun(t, h.dir, rec.Run)
			assert.Equal(t, tc.kept, ok)
			if !tc.broken {
				assert.Equal(t, tc.busy, homeBusy(t, home)[rec.Run] != "")
			}
		})
	}
}

func TestSupervisor_adoptRun(t *testing.T) {
	t.Parallel()

	t.Run("a refusal Desklet did not hear of is reported by the next connection", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		h.api.refuse = stateFailed
		s := newSupervisor(t, h, func(o *SupervisorOpts) { o.Process = "proc_now" })
		s.mu.Lock()
		s.refuse(hoststate.Run{Run: "run_refused", HostID: h.srv.HostID(), Process: "proc_now"}, "no room")
		s.mu.Unlock()
		s.runs.Wait()

		h.api.refuse = ""
		next := newSupervisor(t, h, func(o *SupervisorOpts) { o.Process = "proc_now" })
		require.NoError(t, next.Reconcile(context.Background()))
		_, ok := loadRun(t, h.dir, "run_refused")
		assert.False(t, ok)
	})

	t.Run("a run left to its earlier connection is reconciled once that runner lets go", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := newSupervisor(t, h, func(o *SupervisorOpts) { o.Process = "proc_now" })
		rec := hoststate.Run{Run: "run_late", HostID: h.srv.HostID(), Task: "tsk_late", Agent: "agt1",
			Runtime: "fake", Process: "proc_now", ReapOnly: true}
		require.NoError(t, h.dir.SaveRun(rec))
		home, err := h.dir.TaskHome(hoststate.HomeKey{Runtime: "fake", Agent: "agt1", Task: "tsk_late",
			Class: hoststate.HomeOwner}, rec.Run, proc.BootID())
		require.NoError(t, err)

		require.NoError(t, s.Reconcile(context.Background()))
		s.runs.Wait()
		_, ok := loadRun(t, h.dir, rec.Run)
		require.True(t, ok)

		rec.Process = ""
		require.NoError(t, h.dir.SaveRun(rec))
		s.adoptRun(rec.Run)
		s.runs.Wait()

		_, ok = loadRun(t, h.dir, rec.Run)
		assert.False(t, ok)
		assert.Empty(t, homeBusy(t, home)[rec.Run])
	})
}

func TestRunner_reviewThawsBeforeRetries(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	var mu sync.Mutex
	var r *runner
	var states []string
	h.api.changes = func(string) error {
		mu.Lock()
		defer mu.Unlock()
		if len(states) > 0 {
			return nil
		}
		out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(r.proc.Record().PID)).Output()
		require.NoError(t, err)
		states = append(states, strings.TrimSpace(string(out)))
		return &hostapi.APIError{Status: http.StatusServiceUnavailable, Message: "busy"}
	}

	mu.Lock()
	r, _ = h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{ID: "tsk_thaw", Title: "Thaw",
		Instruction: "#fake write app.txt x\n#fake say done"}}, false)
	mu.Unlock()
	waitRun(t, r)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, states, 1)
	assert.NotContains(t, states[0], "T", "the agent is not left paused while the posts retry")
}
