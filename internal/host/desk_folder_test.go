package host

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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

func deskRun(task, instruction string) fakedesklet.StartRun {
	st := startRun(instruction)
	st.Task.ID, st.Agent.Folder, st.Agent.DeskOnly = task, "fld_removed", true
	return st
}

func desksOf(s *Supervisor) string {
	return folders.OwnFolder(folders.ResolveLoose(s.opts.Home))
}

func said(t *testing.T, h *harness, run string) string {
	t.Helper()
	return strings.ReplaceAll(eventTexts(t, h.srv.Run(run), "message"), "|", "")
}

func TestSupervisor_deskOnly(t *testing.T) {
	t.Parallel()

	t.Run("a task and its question run in the task's own folder", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := newSupervisor(t, h, nil)
		before, err := h.dir.LoadConfig()
		require.NoError(t, err)

		run := h.supervisedRun(t, s, deskRun("tsk_note", "#fake pwd\n#fake edit draft.md text"))
		folder := filepath.Join(desksOf(s), "tsk_note")
		assert.Contains(t, said(t, h, run), folder)
		assert.FileExists(t, filepath.Join(folder, "draft.md"), "a folder that holds files stays")
		if runtime.GOOS != "windows" {
			for _, p := range []string{desksOf(s), folder} {
				info, err := os.Stat(p)
				require.NoError(t, err)
				assert.Equal(t, os.FileMode(0o700), info.Mode().Perm(), p)
			}
		}

		ask := h.srv.AddAsk(run, question("Where?\n#fake pwd"))
		h.dispatch(t, s)
		waitState(t, h, ask, fakedesklet.RunFinished, 2)
		assert.Contains(t, h.srv.Run(ask).Answer, folder)

		after, err := h.dir.LoadConfig()
		require.NoError(t, err)
		assert.Equal(t, before, after, "the folder list stays as the person left it")
	})

	t.Run("two tasks run at once, each in its own folder", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := newSupervisor(t, h, nil)
		one := h.srv.StartRun(deskRun("tsk_one", "#fake wait"))
		two := h.srv.StartRun(deskRun("tsk_two", "#fake wait"))
		h.dispatch(t, s)
		waitState(t, h, one, fakedesklet.RunRunning, 2)
		waitState(t, h, two, fakedesklet.RunRunning, 2)

		assert.Len(t, pids(t, filepath.Join(desksOf(s), "tsk_one")), 1)
		assert.Len(t, pids(t, filepath.Join(desksOf(s), "tsk_two")), 1)
	})

	t.Run("the sandbox opens only the task's folder", func(t *testing.T) {
		t.Parallel()

		wrap, sandboxed := realWrap(t)
		if !sandboxed {
			t.Skip("the sandbox is unavailable here")
		}
		h := newHarness(t)
		s := newSupervisor(t, h, func(o *SupervisorOpts) {
			o.Exe, _ = os.Executable()
			o.Wrap = wrap
		})
		s.SetProtection(*protectedOn())
		s.SetRuntimes([]runtimes.Detected{h.protectedRuntime(t, newVendor(t).URL, true)})
		mine := filepath.Join(desksOf(s), "mine.txt")
		require.NoError(t, os.Mkdir(desksOf(s), 0o700))
		require.NoError(t, os.WriteFile(mine, []byte("secret"), 0o600))

		run := h.supervisedRun(t, s, deskRun("tsk_safe", "#fake write inside.txt fine\n#fake write "+mine+" planted\n"+
			"#fake read "+mine))

		assert.FileExists(t, filepath.Join(desksOf(s), "tsk_safe", "inside.txt"))
		assert.NotContains(t, said(t, h, run), "secret")
		data, err := os.ReadFile(mine)
		require.NoError(t, err)
		assert.Equal(t, "secret", string(data), "other files in ~/Desklet are left alone")
	})
}

func TestSupervisor_deskOnlyRefused(t *testing.T) {
	t.Parallel()

	const pick = " Pick a folder for this agent in Desklet."
	link := func(t *testing.T, path string) {
		t.Helper()
		if err := os.Symlink(t.TempDir(), path); err != nil {
			t.Skipf("no links here: %v", err)
		}
	}
	tests := []struct {
		name  string
		task  string
		setup func(t *testing.T, desks string)
		kept  string
		want  string
	}{
		{name: "~/Desklet is a link", setup: link, kept: ".", want: "is a link." + pick},
		{name: "the task's folder is a link", kept: "tsk_x", want: "is a link." + pick,
			setup: func(t *testing.T, desks string) {
				require.NoError(t, os.Mkdir(desks, 0o700))
				link(t, filepath.Join(desks, "tsk_x"))
			}},
		{name: "the task's folder is a file", kept: "tsk_x", want: "is not a folder." + pick,
			setup: func(t *testing.T, desks string) {
				gittest.Write(t, desks, map[string]string{"tsk_x": "mine"})
			}},
		{name: "~/Desklet is in a git work tree", kept: ".git", want: "is inside a git repository." + pick,
			setup: func(t *testing.T, desks string) {
				require.NoError(t, os.Mkdir(desks, 0o700))
				gittest.Run(t, desks, "init", "-q")
			}},
		{name: "a task id that is a path", task: "../escape", want: textBadTask,
			setup: func(*testing.T, string) {}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			s := newSupervisor(t, h, nil)
			tt.setup(t, desksOf(s))

			task := tt.task
			if task == "" {
				task = "tsk_x"
			}
			run := h.srv.StartRun(deskRun(task, "#fake edit ran.txt x"))
			h.dispatch(t, s)
			waitState(t, h, run, fakedesklet.RunFailed, 1)
			waitIdle(t, s)

			assert.True(t, strings.HasSuffix(h.srv.Run(run).Error, tt.want), h.srv.Run(run).Error)
			assert.NoFileExists(t, filepath.Join(desksOf(s), task, "ran.txt"))
			if tt.kept != "" {
				_, err := os.Lstat(filepath.Join(desksOf(s), tt.kept))
				assert.NoError(t, err, "what the person has there stays")
			}
		})
	}
}

func TestSupervisor_removeDeskFolder(t *testing.T) {
	t.Parallel()

	t.Run("an empty folder goes when the run ends", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		var made bool
		s := newSupervisor(t, h, func(o *SupervisorOpts) {
			o.Exe, _ = os.Executable()
			o.Wrap = func(cmd *exec.Cmd, _ sandbox.Policy) error {
				_, err := os.Stat(cmd.Dir)
				made = err == nil
				return errors.New("no sandbox here")
			}
		})
		s.SetProtection(*protectedOn())
		s.SetRuntimes([]runtimes.Detected{h.protectedRuntime(t, newVendor(t).URL, true)})

		run := h.srv.StartRun(deskRun("tsk_empty", "#fake say done"))
		h.dispatch(t, s)
		waitState(t, h, run, fakedesklet.RunFailed, 1)
		waitIdle(t, s)

		assert.True(t, made)
		assert.NoDirExists(t, filepath.Join(desksOf(s), "tsk_empty"))
		assert.DirExists(t, desksOf(s))
	})

	t.Run("an empty folder another run of the task works in stays", func(t *testing.T) {
		t.Parallel()

		s := newSupervisor(t, newHarness(t), nil)
		folder := filepath.Join(desksOf(s), "tsk_shared")
		require.NoError(t, os.MkdirAll(folder, 0o700))
		rec := hoststate.Run{Run: "run_ended", Cwd: folder, DeskOnly: true}

		s.mu.Lock()
		defer s.mu.Unlock()
		s.active["run_other"] = &runner{folder: runFolder{Path: folder}}
		s.removeDeskFolder(rec)
		assert.DirExists(t, folder)

		delete(s.active, "run_other")
		s.removeDeskFolder(rec)
		assert.NoDirExists(t, folder)
	})

	t.Run("a restart removes what a stopped run left empty", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		s := newSupervisor(t, h, nil)
		run := h.srv.StartRun(deskRun("tsk_left", "#fake say done"))
		folder := filepath.Join(desksOf(s), "tsk_left")
		require.NoError(t, os.MkdirAll(folder, 0o700))
		require.NoError(t, h.dir.SaveRun(hoststate.Run{Run: run, HostID: h.srv.HostID(), Task: "tsk_left", Cwd: folder,
			DeskOnly: true}))

		require.NoError(t, s.Reconcile(context.Background()))
		assert.NoDirExists(t, folder)
	})
}

func TestSupervisor_folderQuestion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		asks    bool
		flags   []string
		resumed bool
	}{
		{name: "the session goes on in the folder", asks: true, resumed: true},
		{name: "a session that does not reopen gets the task and reads the messages", asks: true,
			flags: []string{"--no-resume", "--no-load"}},
		{name: "a server without folder questions gets a plain question", resumed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			record := h.record(t)
			s := newSupervisor(t, h, func(o *SupervisorOpts) {
				o.ServerHas = func(f string) bool { return tt.asks && f == hostapi.ServerFeatureFolderQuestion }
			})
			s.SetRuntimes([]runtimes.Detected{h.runtime(t, tt.flags...)})

			first := h.supervisedRun(t, s, deskRun("tsk_code", "#fake say asked"))
			prompt := lastRecord(t, record)
			assert.Contains(t, prompt, promptDeskOnly)
			assert.Equal(t, tt.asks, strings.Contains(prompt, "needs_folder"))

			next := startRun("#fake say done")
			next.Task.ID, next.Agent.Folder = "tsk_code", h.fld
			next.Resume, next.Recovered = &fakedesklet.StartResume{Session: h.srv.Run(first).SessionID}, recoveredFolder
			h.supervisedRun(t, s, next)

			prompt = lastRecord(t, record)
			assert.NotContains(t, prompt, promptDeskOnly)
			if !tt.resumed {
				assert.Contains(t, prompt, "Instruction:\n  #fake say done")
				assert.Contains(t, prompt, promptGivenNew)
				assert.NotContains(t, prompt, movedPrompt(h.repo), "a new session never worked anywhere else")
				return
			}
			assert.Contains(t, prompt, promptGiven+"\n\n"+movedPrompt(h.repo))
			assert.NotContains(t, prompt, "Instruction:", "the session already has the task")
		})
	}
}

func TestSupervisor_movedSession(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	record := h.record(t)
	s := newSupervisor(t, h, nil)
	followUp := func(st fakedesklet.StartRun, session string) fakedesklet.StartRun {
		st.Resume = &fakedesklet.StartResume{Session: session}
		st.FollowUp = &fakedesklet.FollowUp{Text: "#fake say more", From: fakedesklet.From{Role: "owner"}}
		return st
	}
	project := startRun("#fake say done")
	project.Task.ID, project.Agent.Folder = "tsk_move", h.fld

	run := h.supervisedRun(t, s, project)
	session := h.srv.Run(run).SessionID
	h.supervisedRun(t, s, followUp(project, session))
	assert.NotContains(t, lastRecord(t, record), "Your working folder changed", "the same folder needs no word")

	h.supervisedRun(t, s, followUp(deskRun("tsk_move", "#fake say done"), session))
	folder := filepath.Join(desksOf(s), "tsk_move")
	prompt := lastRecord(t, record)
	assert.Contains(t, prompt, movedPrompt(folder), "a removed folder moves the session to the task's own one")
	assert.Contains(t, prompt, promptDeskOnly)

	ask := h.srv.AddAsk(run, question("Why?\n#fake pwd"))
	h.dispatch(t, s)
	waitState(t, h, ask, fakedesklet.RunFinished, 2)
	assert.Contains(t, lastRecord(t, record), movedPrompt(h.repo), "a question about work in the old folder says so")
}
