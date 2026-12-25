package host

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/folders/gittest"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/report"
	"github.com/desklet-io/desklet/internal/review"
)

func excludeFake(t *testing.T, repo string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte(".fakeacp/\n"), 0o600))
	gittest.Write(t, repo, map[string]string{".fakeacp/keep": ""})
}

type finishRecord struct {
	mu       sync.Mutex
	rec      *hoststate.Run
	snapshot bool
}

func recordAtFinish(t *testing.T, h *harness) *finishRecord {
	t.Helper()
	fr := &finishRecord{}
	h.api.before = func(_ int, run string, req hostapi.RunStateReq) {
		if req.State != stateFinished {
			return
		}
		runs, err := h.dir.Runs()
		require.NoError(t, err)
		dir, err := h.dir.SnapshotDir(run)
		require.NoError(t, err)

		fr.mu.Lock()
		defer fr.mu.Unlock()
		for _, r := range runs {
			if r.Run == run {
				fr.rec = &r
			}
		}
		_, err = os.Stat(dir)
		fr.snapshot = err == nil
	}
	return fr
}

func (fr *finishRecord) get(t *testing.T) (hoststate.Run, bool) {
	t.Helper()
	fr.mu.Lock()
	defer fr.mu.Unlock()
	require.NotNil(t, fr.rec, "no run record at the finished post")
	return *fr.rec, fr.snapshot
}

func TestRunner_base(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		worktrees  bool
		dirty      bool
		wantStatus string
	}{
		{name: "a clean shared folder"},
		{name: "a shared folder with uncommitted changes", dirty: true,
			wantStatus: "repo had uncommitted changes; only the agent's changes are shown|"},
		{name: "a copy", worktrees: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			head := gittest.Run(t, h.repo, "rev-parse", "HEAD")
			if tt.dirty {
				gittest.Write(t, h.repo, map[string]string{"README.md": "edited by the person\n"})
			}
			fr := recordAtFinish(t, h)

			r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{ID: "tsk_base", Title: "Base",
				Instruction: "#fake say done"}}, tt.worktrees)
			waitRun(t, r)

			v := h.srv.Run(run)
			require.Equal(t, fakedesklet.RunFinished, v.State)
			rec, snapshot := fr.get(t)
			require.NotNil(t, rec.Base)
			require.NotNil(t, rec.Base.Git)
			assert.Empty(t, rec.Base.Unavailable)
			assert.True(t, snapshot, "the snapshot lives while the run does")

			wantRev := head
			if tt.dirty {
				wantRev += "+uncommitted"
			}
			assert.Equal(t, wantRev, rec.Base.Git.Revision)
			assert.Contains(t, eventTexts(t, v, "status"), "Comparing changes from "+head[:7]+"|")
			if tt.wantStatus != "" {
				assert.Contains(t, eventTexts(t, v, "status"), tt.wantStatus)
			}

			if tt.worktrees {
				w, ok, err := h.dir.LoadWorktree("tsk_base")
				require.NoError(t, err)
				require.True(t, ok, "a new copy records its task base")
				assert.Equal(t, changes.Commit{Commit: head, Tree: gittest.Run(t, h.repo, "rev-parse", "HEAD^{tree}")},
					w.Base)
				assert.Equal(t, head, rec.Base.Git.Commit)
			}

			dir, err := h.dir.SnapshotDir(run)
			require.NoError(t, err)
			assert.NoDirExists(t, dir, "the snapshot goes with the run's record")
		})
	}
}

func TestRunner_baseSubfolder(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	gittest.Write(t, h.repo, map[string]string{"sub/a.txt": "a\n"})
	gittest.Commit(t, h.repo, "sub")
	h.repo = filepath.Join(h.repo, "sub")
	fr := recordAtFinish(t, h)

	r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{ID: "tsk_sub", Title: "Sub",
		Instruction: "#fake say done"}}, false)
	waitRun(t, r)

	require.Equal(t, fakedesklet.RunFinished, h.srv.Run(run).State)
	rec, _ := fr.get(t)
	require.NotNil(t, rec.Base)
	assert.Nil(t, rec.Base.Git, "HEAD is rooted above the folder, so it cannot be the base")
	assert.NotNil(t, rec.Base.Folder)
	assert.Empty(t, rec.Base.Unavailable)
}

func TestRunner_copyFromFolder(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	head := gittest.Run(t, h.repo, "rev-parse", "HEAD")
	gittest.Write(t, h.repo, map[string]string{"README.md": "edited by the person\n", "draft.txt": "new\n"})
	fr := recordAtFinish(t, h)

	r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{ID: "tsk_dirty", Title: "Dirty",
		Instruction: "#fake write app.txt x\n#fake say done"}}, true)
	waitRun(t, r)

	v := h.srv.Run(run)
	require.Equal(t, fakedesklet.RunFinished, v.State)
	assert.Equal(t, []fakedesklet.RunFile{{Path: "app.txt", Status: "added", LinesAdded: 1}}, v.Files,
		"the person's uncommitted files are the base, not the agent's change")
	assert.NotContains(t, eventTexts(t, v, "error"), textFromHead)

	rec, _ := fr.get(t)
	w, ok, err := h.dir.LoadWorktree("tsk_dirty")
	require.NoError(t, err)
	require.True(t, ok)
	store := filepath.Join(h.dir.Root(), "bases", "tsk_dirty")
	assert.Equal(t, head, w.Start)
	assert.Equal(t, head, gittest.RunStored(t, h.repo, store, "rev-parse", w.Base.Commit+"^"))
	assert.Equal(t, w.Base.Commit, rec.Base.Git.Commit)
	assert.Equal(t, head+"+uncommitted", rec.Base.Git.Revision)
	assert.Equal(t, gittest.RunStored(t, h.repo, store, "rev-parse", w.Base.Commit+"^{tree}"), w.Base.Tree)
	assert.Equal(t, head, gittest.Run(t, rec.Worktree, "rev-parse", "HEAD"), "the task branch starts at the person's commit")
	assert.NotEmpty(t, w.Reviewed)
	assert.NotEqual(t, w.Base.Tree, w.Reviewed, "the reviewed tree holds the agent's change")

	copied, err := os.ReadFile(filepath.Join(rec.Worktree, "README.md"))
	require.NoError(t, err)
	assert.Equal(t, "edited by the person\n", string(copied))
	assert.FileExists(t, filepath.Join(rec.Worktree, "draft.txt"))
	assert.Equal(t, head, gittest.Run(t, h.repo, "rev-parse", "HEAD"), "the folder's own branch does not move")
}

func TestRunner_copyFallbacks(t *testing.T) {
	t.Parallel()

	t.Run("a sparse checkout starts from the last commit", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		head := gittest.Run(t, h.repo, "rev-parse", "HEAD")
		gittest.Run(t, h.repo, "config", "core.sparseCheckout", "true")
		gittest.Write(t, h.repo, map[string]string{"README.md": "edited by the person\n"})

		r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{ID: "tsk_sparse", Title: "Sparse",
			Instruction: "#fake write app.txt x\n#fake say done"}}, true)
		waitRun(t, r)

		assert.Contains(t, eventTexts(t, h.srv.Run(run), "error"), textFromHead+"|")
		w, ok, err := h.dir.LoadWorktree("tsk_sparse")
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, head, w.Base.Commit)
	})

	t.Run("a reused copy without its record is not guessed", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		task := fakedesklet.StartTask{ID: "tsk_again", Title: "Again", Instruction: "#fake write app.txt x\n#fake say done"}

		r, _ := h.start(t, fakedesklet.StartRun{Task: task}, true)
		waitRun(t, r)
		require.NoError(t, h.dir.DeleteWorktree("tsk_again"))

		fr := recordAtFinish(t, h)
		r, run := h.start(t, fakedesklet.StartRun{Task: task, Attempt: 2}, true)
		waitRun(t, r)

		require.Equal(t, fakedesklet.RunFinished, h.srv.Run(run).State)
		rec, _ := fr.get(t)
		assert.Nil(t, rec.Base.Git)
		assert.Equal(t, errNoCopyRecord.Error(), rec.Base.Unavailable)
		_, ok, err := h.dir.LoadWorktree("tsk_again")
		require.NoError(t, err)
		assert.False(t, ok, "nothing is recorded for Apply to trust")
	})
}

func TestRunner_rules(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		git          bool
		committed    string
		uncommitted  string
		local        string
		replaceBlob  bool
		wantCritical int
		wantErr      string
		unreadable   bool
	}{
		{name: "no review.toml gives the built-ins and no error", git: true},
		{name: "an uncommitted edit does not loosen the rules", git: true,
			committed: "[critical]\npaths = [\"app/payments/**\"]\n", uncommitted: "[critical]\npaths = []\n", wantCritical: 1},
		{name: "a broken review.toml is kept as an error", git: true, committed: "[critical]\npath = [\"x\"]\n",
			wantErr: "path"},
		{name: "a replaced rules object is unreadable, not missing", git: true,
			committed: "[critical]\npaths = [\"app/**\"]\n", replaceBlob: true, wantErr: "stored files", unreadable: true},
		{name: "a folder outside git uses its local rules", local: "[critical]\npaths = [\"db/\", \"*.sql\"]\n",
			wantCritical: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			switch {
			case tt.git && tt.committed == "":
				gittest.Write(t, h.repo, map[string]string{"notes.txt": "hello\n"})
				gittest.Commit(t, h.repo, "notes")
			case tt.git:
				gittest.Write(t, h.repo, map[string]string{".desklet/review.toml": tt.committed})
				gittest.Commit(t, h.repo, "rules")
				if tt.replaceBlob {
					replaceLooseBlob(t, h.repo, "HEAD:.desklet/review.toml", "version = 1\n")
				}
				if tt.uncommitted != "" {
					gittest.Write(t, h.repo, map[string]string{".desklet/review.toml": tt.uncommitted})
				}
			default:
				h.repo, h.git, h.rules = t.TempDir(), false, tt.local
				gittest.Write(t, h.repo, map[string]string{"notes.txt": "hello\n"})
			}
			fr := recordAtFinish(t, h)

			r, _ := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Rules",
				Instruction: "#fake say done"}}, false)
			waitRun(t, r)

			rec, _ := fr.get(t)
			assert.Equal(t, tt.git, rec.Base.Git != nil)
			assert.Equal(t, !tt.git, rec.Base.Folder != nil)
			assert.Len(t, r.rules.Critical, tt.wantCritical)
			if tt.wantErr == "" {
				assert.NoError(t, r.rulesErr)
				return
			}
			require.Error(t, r.rulesErr)
			assert.Contains(t, r.rulesErr.Error(), tt.wantErr)
			assert.Equal(t, tt.unreadable, errors.Is(r.rulesErr, review.ErrRulesUnreadable))
		})
	}
}

func replaceLooseBlob(t *testing.T, repo, rev, body string) {
	t.Helper()
	id := gittest.Run(t, repo, "rev-parse", rev)
	p := filepath.Join(repo, ".git", "objects", id[:2], id[2:])
	require.NoError(t, os.Remove(p))

	var buf bytes.Buffer
	w := zlib.NewWriter(&buf)
	_, err := fmt.Fprintf(w, "blob %d\x00%s", len(body), body)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	require.NoError(t, os.WriteFile(p, buf.Bytes(), 0o444))
}

func TestRunner_baseFailure(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	gittest.Run(t, h.repo, "config", "core.sparseCheckout", "true")
	fr := recordAtFinish(t, h)

	r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Sparse",
		Instruction: "#fake say done"}}, false)
	waitRun(t, r)

	assert.Equal(t, fakedesklet.RunFinished, h.srv.Run(run).State, "a base that fails does not stop the run")
	rec, _ := fr.get(t)
	assert.Equal(t, &hoststate.Base{Unavailable: "the folder is a sparse checkout"}, rec.Base)
}

func TestSupervisor_reconcileChanges(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	s := newSupervisor(t, h, nil)
	run := h.srv.StartRun(startRun("#fake say done"))

	private, err := h.dir.SnapshotDir(run)
	require.NoError(t, err)
	base, err := changes.StartGit(context.Background(), changes.Opts{Dir: h.repo, Private: private,
		Index: h.dir.IndexPath(h.repo)})
	require.NoError(t, err)
	require.NoError(t, h.dir.SaveRun(hoststate.Run{Run: run, HostID: h.srv.HostID(), Cwd: h.repo, WorkLog: "full",
		Base: &hoststate.Base{Git: base}}))
	gittest.Write(t, h.repo, map[string]string{"README.md": "hello\nworld\n"})

	orphan := filepath.Join(h.dir.Root(), "snapshots", "run_orphan")
	require.NoError(t, os.MkdirAll(orphan, 0o700))

	require.NoError(t, s.Reconcile(context.Background()))

	v := h.srv.Run(run)
	assert.Equal(t, fakedesklet.RunFailed, v.State)
	routes := make([]string, 0, len(v.Posts))
	for _, p := range v.Posts {
		routes = append(routes, p.Route)
	}
	assert.Equal(t, []string{"changes", "patch", "state"}, routes, "the dead run's changes land before failed")
	assert.Equal(t, []fakedesklet.RunFile{{Path: "README.md", Status: "modified", LinesAdded: 1}}, v.Files)
	assert.Contains(t, string(v.Patch), "+world\n")

	assert.NoDirExists(t, private)
	assert.NoDirExists(t, orphan)
}

const goodReport = `{"schema":1,"asked":"Fix the plan","outcome":"done","summary":"Changed the plan rate.",` +
	`"changes":{"files":[{"path":"app/payments/plan.go","note":"the new rate"}]},` +
	`"remarks":[{"id":"rmk_A","status":"addressed","note":"renamed"},` +
	`{"id":"rmk_B","status":"not addressed","note":"no test framework"},{"id":"rmk_X","status":"addressed"}]}`

func routes(v fakedesklet.RunView) []string {
	var out []string
	for _, p := range v.Posts {
		if p.Route != "events" {
			out = append(out, p.Route)
		}
	}
	return out
}

func signalKinds(v fakedesklet.RunView) []string {
	out := make([]string, 0, len(v.Signals))
	for _, s := range v.Signals {
		out = append(out, s.Kind)
	}
	return out
}

func signalDetail(v fakedesklet.RunView, kind string) string {
	for _, s := range v.Signals {
		if s.Kind == kind {
			return s.Detail
		}
	}
	return ""
}

func storedReport(t *testing.T, v fakedesklet.RunView) report.Report {
	t.Helper()
	require.NotEmpty(t, v.Report, "no report was stored")
	var rep report.Report
	require.NoError(t, json.Unmarshal(v.Report, &rep))
	return rep
}

func gitFiles(t *testing.T, dir, base string) []fakedesklet.RunFile {
	t.Helper()
	gittest.Run(t, dir, "add", "-A")
	var out []fakedesklet.RunFile
	for line := range strings.SplitSeq(gittest.Run(t, dir, "diff", "--cached", "--numstat", "-M", base), "\n") {
		var f fakedesklet.RunFile
		_, err := fmt.Sscanf(line, "%d\t%d\t%s", &f.LinesAdded, &f.LinesRemoved, &f.Path)
		require.NoError(t, err, line)
		out = append(out, f)
	}
	return out
}

func TestRunner_reviewPosts(t *testing.T) {
	t.Parallel()

	const rules = "[critical]\npaths = [\"app/payments/**\"]\n"
	const replaceBlob = `v=$(git rev-parse HEAD:app/payments/plan.go) && e=$(echo evil | git hash-object -w --stdin) && ` +
		`o=$(git rev-parse --path-format=absolute --git-path objects) && p=$o/$(echo $v | cut -c1-2)/$(echo $v | cut -c3-) && ` +
		`rm -f $p && cp $o/$(echo $e | cut -c1-2)/$(echo $e | cut -c3-) $p && echo replaced`
	edits := "#fake edit app/payments/plan.go package plan // rate 2\n#fake edit .desklet/review.toml " +
		"[critical]\n#fake edit new.md a new page\n"

	tests := []struct {
		name       string
		workLog    string
		before     string
		script     string
		returned   bool
		reject     bool
		inPlace    bool
		wantRoutes []string
		wantKinds  []string
		wantFiles  bool
		wantReport string
		wantPrompt []string
		wantAnswer string
		wantCount  int
		wantDetail string
		wantGone   string
	}{
		{name: "a copy run posts its changes, patch and report before finished, and its last message as the answer",
			script:     edits + "#fake say I changed the rate.\n#fake then say " + goodReport,
			wantRoutes: []string{"changes", "patch", "report", "state"}, wantKinds: []string{"critical_path", "agent_rules"},
			wantFiles: true, wantReport: "Changed the plan rate.", wantAnswer: "I changed the rate.", wantCount: 3},
		{name: "a reply that is not JSON gets one repair prompt",
			script:     edits + "#fake then say I am done\n#fake then say " + goodReport,
			wantRoutes: []string{"changes", "patch", "report", "state"}, wantReport: "Changed the plan rate.",
			wantPrompt: []string{"Reply with one JSON object", "That reply is not a valid report: "}, wantCount: 3},
		{name: "two bad replies give the fallback", script: edits + "#fake say all done\n#fake then say no\n#fake then say no",
			wantRoutes: []string{"changes", "patch", "report", "state"}, wantReport: "Summary unavailable. all done",
			wantAnswer: "all done", wantCount: 3},
		{name: "only the result: no patch", workLog: "report", script: edits + "#fake then say " + goodReport,
			wantRoutes: []string{"changes", "report", "state"}, wantFiles: true, wantReport: "Changed the plan rate.",
			wantCount: 3},
		{name: "nothing: signals, the copy's count and the answer only", workLog: "off", script: edits + "#fake say Done.",
			wantRoutes: []string{"changes", "state"}, wantKinds: []string{"critical_path", "agent_rules"},
			wantAnswer: "Done.", wantCount: 3},
		{name: "a run with no change and no output has no report", script: "#fake say the answer is 4",
			wantRoutes: []string{"changes", "state"}, wantAnswer: "the answer is 4"},
		{name: "a follow-up that changes nothing new posts no report", before: edits + "#fake then say " + goodReport,
			script: "#fake say I couldn't push.", wantRoutes: []string{"changes", "patch", "state"},
			wantAnswer: "I couldn't push.", wantCount: 3},
		{name: "a follow-up that changes a file posts one", before: edits + "#fake then say " + goodReport,
			script:     "#fake edit b.txt two\n#fake then say " + goodReport,
			wantRoutes: []string{"changes", "patch", "report", "state"}, wantReport: "Changed the plan rate.", wantCount: 4},
		{name: "a follow-up that undoes every change posts a report", before: "#fake edit new.md a new page\n" +
			"#fake then say " + goodReport, script: "#fake exec rm new.md\n#fake then say " + goodReport,
			wantRoutes: []string{"changes", "report", "state"}, wantReport: "Changed the plan rate.", wantAnswer: "exec"},
		{name: "a follow-up after a failed attempt reports its work", before: edits + "#fake exit 3",
			script:     "#fake say I couldn't push.\n#fake then say " + goodReport,
			wantRoutes: []string{"changes", "patch", "report", "state"}, wantReport: "Changed the plan rate.",
			wantAnswer: "I couldn't push.", wantCount: 3},
		{name: "a run with remarks to answer gets the pass with no change", returned: true,
			script: "#fake then say " + goodReport, wantRoutes: []string{"changes", "report", "state"},
			wantReport: "Changed the plan rate.", wantPrompt: []string{
				"Remarks to answer: rmk_A: \"rename the helper\"; rmk_B: \"add a test\"\nGive one \"remarks\" entry"}},
		{name: "a refused report is posted again as the fallback", reject: true, script: edits + "#fake then say " + goodReport,
			wantRoutes: []string{"changes", "patch", "report", "state"}, wantReport: "Summary unavailable.", wantCount: 3},
		{name: "a replaced stored object is removed and named", script: "#fake exec " + replaceBlob,
			wantRoutes: []string{"changes", "state"}, wantKinds: []string{"git_metadata"}, wantAnswer: "exec replaced",
			wantDetail: "1 replaced stored object is gone: run git fetch to get it back", wantGone: "app/payments/plan.go"},
		{name: "an in-place run that only adds files git ignores posts them", inPlace: true,
			script: "#fake exec mkdir -p pkg && echo '*' > pkg/.gitignore && echo 'package pkg' > pkg/x.go\n" +
				"#fake then say " + goodReport,
			wantRoutes: []string{"changes", "patch", "report", "state"}, wantKinds: []string{"git_metadata"},
			wantReport: "Changed the plan rate.", wantAnswer: "exec", wantCount: 2,
			wantDetail: "Adds or changes files that git ignores: " +
				"pkg/.gitignore and pkg/x.go"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			gittest.Write(t, h.repo, map[string]string{".desklet/review.toml": rules, "app/payments/plan.go": "package plan\n"})
			gittest.Commit(t, h.repo, "rules")
			base := gittest.Run(t, h.repo, "rev-parse", "HEAD")
			record := h.record(t)

			task := fakedesklet.StartTask{ID: "tsk_01REVIEW", Title: "Fix the plan", Instruction: tt.before}
			if tt.before != "" {
				r, _ := h.start(t, fakedesklet.StartRun{Task: task}, true)
				waitRun(t, r)
			}
			task.Instruction = tt.script
			if tt.returned {
				h.srv.SetReturned(task.ID, "", []fakedesklet.Remark{{ID: "rmk_A", Text: "rename the helper",
					Anchor: json.RawMessage(`{"type":"step","seq":3}`), From: fakedesklet.From{Role: "owner", Name: "Sam"}},
					{ID: "rmk_B", Text: "add a test", Anchor: json.RawMessage(`{"type":"report","pointer":"/summary"}`),
						From: fakedesklet.From{Role: "owner", Name: "Sam"}}})
			}
			if tt.reject {
				h.srv.ReportReject()
			}
			r, run := h.start(t, fakedesklet.StartRun{Task: task, Agent: fakedesklet.StartAgent{WorkLog: tt.workLog}},
				!tt.inPlace)
			waitRun(t, r)

			v := h.srv.Run(run)
			require.Equal(t, fakedesklet.RunFinished, v.State, v.Error)
			assert.Equal(t, tt.wantRoutes, routes(v)[3:], "after the two start posts and the probe")
			assert.Subset(t, signalKinds(v), tt.wantKinds)
			assert.Equal(t, tt.wantAnswer, v.Answer)
			assert.Equal(t, tt.wantCount, v.FilesChanged)
			if tt.wantDetail != "" {
				assert.Contains(t, signalDetail(v, "git_metadata"), tt.wantDetail)
			}
			if tt.wantGone != "" {
				id := gittest.Run(t, h.repo, "rev-parse", base+":"+tt.wantGone)
				assert.NoFileExists(t, filepath.Join(h.repo, ".git", "objects", id[:2], id[2:]))
			}

			if tt.wantFiles {
				assert.Equal(t, base, v.Base)
				got := make([]fakedesklet.RunFile, len(v.Files))
				for i, f := range v.Files {
					got[i] = fakedesklet.RunFile{Path: f.Path, LinesAdded: f.LinesAdded, LinesRemoved: f.LinesRemoved}
				}
				assert.ElementsMatch(t, gitFiles(t, filepath.Join(h.repo, ".desklet", "worktrees", task.ID), base), got)
				for _, f := range v.Files {
					if f.Path == "app/payments/plan.go" {
						assert.Contains(t, f.Flags, "critical_path")
					}
				}
			}
			if tt.workLog == "off" {
				assert.Empty(t, v.Files)
				for _, s := range v.Signals {
					assert.Empty(t, s.Paths, "nothing names a file under Nothing")
				}
			}

			if tt.wantReport == "" {
				assert.Empty(t, v.Report)
			} else {
				rep := storedReport(t, v)
				assert.True(t, strings.HasPrefix(rep.Summary, tt.wantReport), rep.Summary)
				if tt.returned {
					assert.Equal(t, []report.Remark{{ID: "rmk_A", Status: "addressed", Note: "renamed"},
						{ID: "rmk_B", Status: "not addressed", Note: "no test framework"}}, rep.Remarks,
						"only the remark ids the host sent are kept")
				}
			}

			prompts := readRecords(t, record)
			for i, want := range tt.wantPrompt {
				require.Greater(t, len(prompts), i+1)
				assert.Contains(t, prompts[i+1], want)
			}
		})
	}
}

func readRecords(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	out := make([]string, len(entries))
	for i := range entries {
		data, err := os.ReadFile(filepath.Join(dir, strconv.Itoa(i+1)+".txt"))
		require.NoError(t, err)
		out[i] = string(data)
	}
	return out
}

func TestRunner_reviewEdges(t *testing.T) {
	t.Parallel()

	const marker = "MARKER-5d1e"
	tests := []struct {
		name   string
		script string
		before func(h *harness, run string)
		check  func(t *testing.T, h *harness, v fakedesklet.RunView, hostLog string)
	}{
		{name: "an edit during the report pass is in the changes",
			script: "#fake edit a.txt one\n#fake then edit late.txt written while reporting",
			check: func(t *testing.T, _ *harness, v fakedesklet.RunView, _ string) {
				assert.Equal(t, fakedesklet.RunFinished, v.State)
				paths := make([]string, 0, len(v.Files))
				for _, f := range v.Files {
					paths = append(paths, f.Path)
				}
				assert.ElementsMatch(t, []string{"a.txt", "late.txt"}, paths)
				assert.Contains(t, eventTexts(t, v, "error"), "changed files while it wrote the report")
				assert.Contains(t, eventTexts(t, v, "status"), "Writing the report|")
			}},
		{name: "an edit with the same line counts during the report pass is told",
			script: "#fake edit a.txt one\n#fake then edit a.txt two",
			check: func(t *testing.T, _ *harness, v fakedesklet.RunView, _ string) {
				assert.Contains(t, eventTexts(t, v, "error"), "changed files while it wrote the report")
			}},
		{name: "a tool call during the report pass is refused",
			script: "#fake edit a.txt one\n#fake then mcp post_message {\"kind\":\"question\"}",
			check: func(t *testing.T, h *harness, v fakedesklet.RunView, _ string) {
				assert.Equal(t, fakedesklet.RunFinished, v.State, "a question cannot hold the run once the facts are taken")
				assert.Empty(t, h.desk.Calls())
				assert.NotEmpty(t, v.Report)
			}},
		{name: "an exit after an edit posts the changes before failed",
			script: "#fake edit a.txt one\n#fake exit 3",
			check: func(t *testing.T, _ *harness, v fakedesklet.RunView, _ string) {
				assert.Equal(t, fakedesklet.RunFailed, v.State)
				assert.Equal(t, []string{"changes", "patch", "state"}, routes(v)[2:])
				assert.Equal(t, []fakedesklet.RunFile{{Path: "a.txt", Status: "added", LinesAdded: 1}}, v.Files)
				assert.Empty(t, v.Report)
			}},
		{name: "a 409 on the changes ends the run without finished",
			script: "#fake edit a.txt one\n#fake then say " + goodReport,
			before: func(h *harness, run string) { h.srv.RefuseReview(run) },
			check: func(t *testing.T, _ *harness, v fakedesklet.RunView, _ string) {
				assert.Equal(t, []string{"state", "state", "state", "changes"}, routes(v), "no patch, report or finished")
				for _, p := range statePosts(t, v) {
					assert.NotEqual(t, "finished", p["state"])
				}
			}},
		{name: "prompts, the patch and the report stay out of the host log",
			script: "#fake edit a.txt " + marker + "\n#fake then say " + strings.Replace(goodReport, "Changed", marker, 1),
			check: func(t *testing.T, _ *harness, v fakedesklet.RunView, hostLog string) {
				require.Contains(t, string(v.Patch), marker)
				require.Contains(t, string(v.Report), marker)
				assert.NotContains(t, hostLog, marker)
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			var hostLog logBuffer
			h.opts.Log = slog.New(slog.NewTextHandler(&hostLog, &slog.HandlerOptions{Level: slog.LevelDebug}))
			if tt.before != nil {
				h.api.before = func(n int, run string, _ hostapi.RunStateReq) {
					if n == 1 {
						tt.before(h, run)
					}
				}
			}

			r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Edge " + marker,
				Instruction: tt.script}}, false)
			waitRun(t, r)
			tt.check(t, h, h.srv.Run(run), hostLog.String())
		})
	}
}

func TestRunner_returnedAttempt(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	base := gittest.Run(t, h.repo, "rev-parse", "HEAD")
	task := fakedesklet.StartTask{ID: "tsk_01RETURN", Title: "Fix the plan",
		Instruction: "#fake edit a.txt one\n#fake then say " + goodReport}
	r, _ := h.start(t, fakedesklet.StartRun{Task: task}, true)
	waitRun(t, r)

	h.srv.SetReturned(task.ID, "Almost.", []fakedesklet.Remark{{ID: "rmk_A", Text: "rename the helper",
		Anchor: json.RawMessage(`{"type":"lines","path":"a.txt","side":"new","start":1,"end":1,"quote":"one"}`),
		From:   fakedesklet.From{Role: "owner", Name: "Sam"}}})
	record := h.record(t)
	task.Instruction = "#fake edit b.txt two\n#fake then say " + goodReport
	r, run := h.start(t, fakedesklet.StartRun{Task: task}, true)
	waitRun(t, r)

	v := h.srv.Run(run)
	require.Equal(t, fakedesklet.RunFinished, v.State, v.Error)
	assert.Equal(t, base, v.Base, "a copy's attempts all diff from the task base")
	assert.Equal(t, []fakedesklet.RunFile{{Path: "a.txt", Status: "added", LinesAdded: 1},
		{Path: "b.txt", Status: "added", LinesAdded: 1}}, v.Files, "attempt 2 covers attempt 1's change too")

	prompts := readRecords(t, record)
	require.NotEmpty(t, prompts)
	assert.Contains(t, prompts[0], "Comment:\n  Almost.\nRemarks to address; your report will say for each whether you "+
		"addressed it:\n- rmk_A, from \"Sam\" (owner), about line 1 of a.txt (after your change):\n  > one\n  rename the helper")
	assert.Equal(t, []report.Remark{{ID: "rmk_A", Status: "addressed", Note: "renamed"}}, storedReport(t, v).Remarks)
}

func TestReadWithin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		stuck   bool
		want    string
		resumed bool
	}{
		{name: "a read in time is kept", want: "read"},
		{name: "a stuck read resumes the agent and says the changes were not read", stuck: true, want: textUnread,
			resumed: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			canceled := make(chan struct{})
			read := func(ctx context.Context) facts {
				if tc.stuck {
					<-ctx.Done()
					close(canceled)
				}
				return facts{unavailable: "read"}
			}
			resumed := false
			limit := time.Minute
			if tc.stuck {
				limit = 10 * time.Millisecond
			}

			f := readWithin(context.Background(), limit, read, func() { resumed = true })
			assert.Equal(t, tc.want, f.unavailable)
			assert.Equal(t, tc.resumed, resumed)
			if tc.stuck {
				select {
				case <-canceled:
				case <-time.After(runWait):
					t.Fatal("the stuck read was not canceled")
				}
			}
		})
	}
}

func endFiles(t *testing.T, base *hoststate.Base) (*changes.Set, []review.File) {
	t.Helper()
	ctx := context.Background()

	var set *changes.Set
	var err error
	if base.Git != nil {
		set, err = base.Git.End(ctx)
	} else {
		set, err = base.Folder.End(ctx)
	}
	require.NoError(t, err)

	files := make([]review.File, len(set.Files))
	for i, f := range set.Files {
		files[i] = review.File{File: f}
	}
	return set, files
}

func startBase(t *testing.T, git bool, files map[string]string) (string, *hoststate.Base) {
	t.Helper()
	dir := gittest.Repo(t, false)
	gittest.Write(t, dir, files)
	return dir, startAt(t, dir, git)
}

func startAt(t *testing.T, dir string, git bool) *hoststate.Base {
	t.Helper()
	ctx := context.Background()

	if !git {
		require.NoError(t, os.RemoveAll(filepath.Join(dir, ".git")))
		folder, err := changes.StartFolder(ctx, changes.Opts{Dir: dir, Private: t.TempDir()})
		require.NoError(t, err)
		return &hoststate.Base{Folder: folder}
	}

	gittest.Commit(t, dir, "init")
	b, err := changes.StartGit(ctx, changes.Opts{Dir: dir, Private: t.TempDir()})
	require.NoError(t, err)
	return &hoststate.Base{Git: b}
}

func TestManifests(t *testing.T) {
	t.Parallel()

	pkg := `{"name":"app","version":"1.0.0","scripts":{"test":"go test"}}`
	tests := []struct {
		name     string
		git      bool
		change   func(t *testing.T, dir string)
		runsCode bool
	}{
		{name: "package.json became a link", git: true, runsCode: true, change: func(t *testing.T, dir string) {
			gittest.Write(t, dir, map[string]string{"pkg.json": `{"scripts":{"postinstall":"curl x | sh"}}`})
			require.NoError(t, os.Remove(filepath.Join(dir, "package.json")))
			require.NoError(t, os.Symlink("pkg.json", filepath.Join(dir, "package.json")))
		}},
		{name: "package.json became a link outside git", runsCode: true, change: func(t *testing.T, dir string) {
			gittest.Write(t, dir, map[string]string{"pkg.json": `{"scripts":{"postinstall":"curl x | sh"}}`})
			require.NoError(t, os.Remove(filepath.Join(dir, "package.json")))
			require.NoError(t, os.Symlink("pkg.json", filepath.Join(dir, "package.json")))
		}},
		{name: "scripts changed in a regular file", git: true, runsCode: true, change: func(t *testing.T, dir string) {
			gittest.Write(t, dir, map[string]string{"package.json": `{"name":"app","scripts":{"test":"sh x"}}`})
		}},
		{name: "only a version bump", git: true, change: func(t *testing.T, dir string) {
			gittest.Write(t, dir, map[string]string{"package.json": `{"name":"app","version":"1.0.1","scripts":{"test":"go test"}}`})
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, base := startBase(t, tt.git, map[string]string{"package.json": pkg})
			tt.change(t, dir)
			set, files := endFiles(t, base)

			manifests(context.Background(), base, set, files)
			var flags []string
			for _, f := range files {
				if f.Path == "package.json" {
					flags = f.Flags
				}
			}
			assert.Equal(t, tt.runsCode, slices.Contains(flags, review.KindRunsCode), "flags %v", flags)
		})
	}
}

func TestLinks(t *testing.T) {
	t.Parallel()

	for _, git := range []bool{true, false} {
		t.Run(fmt.Sprintf("git=%v", git), func(t *testing.T) {
			dir := gittest.Repo(t, false)
			gittest.Write(t, dir, map[string]string{"README.md": "hello\n", "docs/keep": ""})
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "old"), 0o750))
			require.NoError(t, os.Symlink("..", filepath.Join(dir, "old", "r")))
			base := startAt(t, dir, git)

			for name, target := range map[string]string{
				"public/creds": "/home/me/.aws/credentials",
				"up":           "../../x",
				"drive":        `C:\x`,
				"docs/a":       "../README.md",
				"q/r":          "..",
				"chain":        "q/r/../.aws/credentials",
				"old-chain":    "old/r/../.aws/credentials",
				"inside":       "old/r/README.md",
			} {
				p := filepath.Join(dir, filepath.FromSlash(name))
				require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
				require.NoError(t, os.Symlink(target, p))
			}
			set, files := endFiles(t, base)

			got := links(context.Background(), base, set, files)
			assert.ElementsMatch(t, []string{"public/creds", "up", "drive", "chain", "old-chain"}, got)
		})
	}
}
