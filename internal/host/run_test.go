package host

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/acp"
	"github.com/desklet-io/desklet/internal/acp/acptest"
	"github.com/desklet-io/desklet/internal/fakedesklet"
	"github.com/desklet-io/desklet/internal/folders/gittest"
	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/gitops"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/proc"
	"github.com/desklet-io/desklet/internal/runtimes"
)

// a slow CI machine needs most of a minute for a run's git calls; only a hang reaches these
const (
	runWait        = 2 * time.Minute
	agentStartWait = time.Minute
)

type staticTokens string

func (s staticTokens) Token(context.Context) (string, error)           { return string(s), nil }
func (s staticTokens) Refresh(context.Context, string) (string, error) { return string(s), nil }

type hookAPI struct {
	runAPI
	mu      sync.Mutex
	posts   int
	before  func(n int, run string, req hostapi.RunStateReq)
	refuse  string
	err     error
	changes func(run string) error
}

func (h *hookAPI) Changes(ctx context.Context, run string, req hostapi.ChangesReq) (bool, error) {
	if h.changes != nil {
		if err := h.changes(run); err != nil {
			return false, err
		}
	}
	return h.runAPI.Changes(ctx, run, req)
}

func (h *hookAPI) RunState(ctx context.Context, run string, req hostapi.RunStateReq) (string, error) {
	h.mu.Lock()
	h.posts++
	n := h.posts
	h.mu.Unlock()
	if h.before != nil {
		h.before(n, run, req)
	}
	if req.State == h.refuse {
		return "", &hostapi.APIError{Status: http.StatusConflict, Message: "refused"}
	}
	if h.err != nil {
		return "", h.err
	}
	return h.runAPI.RunState(ctx, run, req)
}

type harness struct {
	srv       *fakedesklet.Server
	desk      *deskMCP
	api       *hookAPI
	gw        *gateway.Gateway
	dir       *hoststate.Dir
	repo      string
	git       bool
	own       bool
	rules     string
	fld       string
	opts      runOpts
	copies    *copyLocks
	rt        *runtimes.Detected
	protected bool

	askSession string
	delivered  map[int64]bool
	results    map[int64]string
	env        []string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	h := &harness{repo: gittest.Repo(t, true), git: true, desk: &deskMCP{}, delivered: map[int64]bool{},
		results: map[int64]string{}, copies: newCopyLocks()}
	excludeFake(t, h.repo)
	h.desk.srv = func() *fakedesklet.Server { return h.srv }
	h.srv = fakedesklet.New(t, fakedesklet.Opts{MCP: h.desk.handler()})

	access, _ := h.srv.IssueHostTokens()
	session := hostapi.NewSession()
	client := hostapi.New(hostapi.Opts{BaseURL: h.srv.URL(), Tokens: staticTokens(access), Session: session})
	res, err := client.PutState(ctx, hostapi.State{
		Name: "Mac", Platform: "macos", OSVersion: "macOS 27.0", AppVersion: "1.0.0", Protection: "none", MaxRuns: 2,
		Runtimes: []hostapi.Runtime{{ID: "fake", Name: "Fake agent", Version: "1.0.0", SignedIn: true}},
		Folders:  []hostapi.Folder{{Path: "~/repo", Label: "repo", Git: true, Deliver: "pr"}},
	})
	require.NoError(t, err)
	h.fld = res.Folders[0].ID
	h.api = &hookAPI{runAPI: client}

	h.gw = gateway.New(gateway.Opts{Endpoint: h.srv.URL() + "/mcp", Tokens: staticTokens(access), Session: session})
	h.gw.Start(ctx)

	h.dir, err = hoststate.Open(t.TempDir())
	require.NoError(t, err)

	h.opts = runOpts{
		API: h.api, Gateway: h.gw, Dir: h.dir, Worktrees: copyWorktrees(h.dir),
		Git: gitops.New(gitops.Opts{}), Log: slog.New(slog.DiscardHandler), Version: "1.0.0",
		StartTimeout: agentStartWait, Backoff: time.Millisecond,
	}
	return h
}

func (h *harness) start(t *testing.T, st fakedesklet.StartRun, worktrees bool, flags ...string) (r *runner, run string) {
	t.Helper()
	run = h.srv.StartRun(st)

	var start hostapi.Start
	for _, c := range h.srv.Commands() {
		if c.Kind == hostapi.KindStart && c.Run == run {
			require.NoError(t, json.Unmarshal(c.Payload, &start))
		}
	}
	require.Equal(t, run, start.Run)

	rt := h.rt
	if rt == nil {
		d := h.runtime(t, flags...)
		rt = &d
	}
	r = newRunner(h.opts, start, runFolder{Path: h.repo, Label: "repo", Git: h.git, Copies: worktrees, Own: h.own,
		Rules: h.rules}, *rt,
		hoststate.Run{Run: run, Task: start.Task.ID, Agent: start.Agent.ID, Folder: start.Agent.Folder, Runtime: "fake"})
	r.protected, r.computer = h.protected, "Mac"
	go r.run(context.Background())
	t.Cleanup(func() { waitRun(t, r) })
	return r, run
}

func (h *harness) runtime(t *testing.T, flags ...string) runtimes.Detected {
	t.Helper()
	spec := runtimes.Spec{
		ID: "fake", Name: "Fake agent", Program: acptest.Build(t), VersionArgs: []string{"--version"},
		NativeArgs: flags, Ignore: []string{".fakeacp"}, PassEnv: []string{"FAKE_ACP_RECORD"},
		HomeEnv: "FAKE_ACP_HOME", Modes: []string{"plan", "acceptEdits"}, AskMode: "plan", DefaultMode: "default",
		SignedIn:   func(context.Context, runtimes.Run, string) bool { return true },
		UsageLimit: claudeUsageLimit(t),
	}
	rt := runtimes.Detect(context.Background(), []runtimes.Spec{spec}, h.dir, append(os.Environ(), h.env...))[0]
	require.True(t, rt.Runnable(), rt.Problem)
	return rt
}

func (h *harness) record(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	h.env = append(h.env, "FAKE_ACP_RECORD="+dir)
	return dir
}

func claudeUsageLimit(t *testing.T) runtimes.UsageLimit {
	t.Helper()
	for _, s := range runtimes.Builtin() {
		if s.ID == "claude-code" {
			return s.UsageLimit
		}
	}
	t.Fatal("no Claude Code spec")
	return nil
}

func (h *harness) deliver(t *testing.T, r *runner, run string) {
	t.Helper()
	var msgs []hostapi.TaskMessage
	for _, c := range h.srv.Commands() {
		if c.Kind != hostapi.KindMessage || c.Run != run || h.delivered[c.Seq] {
			continue
		}
		h.delivered[c.Seq] = true
		var m hostapi.Message
		require.NoError(t, json.Unmarshal(c.Payload, &m))
		msgs = append(msgs, m.Message)
	}
	r.message(msgs...)
}

func waitRun(t *testing.T, r *runner) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(runWait):
		t.Fatal("the run did not end")
	}
}

func statePosts(t *testing.T, v fakedesklet.RunView) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, p := range v.Posts {
		if p.Route != "state" {
			continue
		}
		var m map[string]any
		require.NoError(t, json.Unmarshal(p.Body, &m))
		out = append(out, m)
	}
	return out
}

func eventTexts(t *testing.T, v fakedesklet.RunView, kind string) string {
	t.Helper()
	var b strings.Builder
	for _, e := range v.Events {
		if e.Kind != kind {
			continue
		}
		var p struct {
			Text string `json:"text"`
		}
		require.NoError(t, json.Unmarshal(e.Payload, &p))
		b.WriteString(p.Text + "|")
	}
	return b.String()
}

func agentPID(t *testing.T, cwd string) int {
	t.Helper()
	ps := pids(t, cwd)
	require.Len(t, ps, 1)
	return ps[0]
}

func TestRunner_finished(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Notes",
		Instruction: "#fake say hello\n#fake mcp put_item {\"title\":\"Result\"}\n#fake usage 10 100"}}, false)
	waitRun(t, r)

	v := h.srv.Run(run)
	assert.Equal(t, fakedesklet.RunFinished, v.State)
	posts := statePosts(t, v)
	require.Len(t, posts, 4)
	assert.Equal(t, map[string]any{"state": "running"}, posts[0])
	assert.Equal(t, map[string]any{"state": "running", "runtime_session_id": "sess_1"}, posts[1])
	assert.Equal(t, map[string]any{"state": "running"}, posts[2], "the probe asks whether the turn was the last")
	assert.Equal(t, map[string]any{"state": "finished", "usage": map[string]any{"used": float64(10), "size": float64(100)},
		"answer": "helloput"}, posts[3], "the answer is the turn's last message, the tool's result included")

	assert.Equal(t, []mcpCall{{Tool: "put_item", Run: run, Args: `{"title":"Result"}`}}, h.desk.Calls())
	assert.Contains(t, eventTexts(t, v, "status"), "Started Fake agent 1.0.0 in repo|")
	assert.True(t, strings.HasPrefix(eventTexts(t, v, "message"), "hello"), eventTexts(t, v, "message"))
	assert.Equal(t, "state", v.Posts[len(v.Posts)-1].Route, "the last chunks land before finished")

	_, err := proc.Identity(agentPID(t, h.repo))
	require.Error(t, err, "the agent must be stopped after finished")
	runs, err := h.dir.Runs()
	require.NoError(t, err)
	assert.Empty(t, runs)
	assert.NoDirExists(t, filepath.Join(h.dir.Root(), "tmp", run))
}

func TestRunner_lowerPriority(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("process priority is a unix setting")
	}
	h := newHarness(t)
	h.opts.Exe, _ = os.Executable()
	r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Nice",
		Instruction: "#fake exec ps -o nice= -p $$"}}, false)
	waitRun(t, r)

	assert.Equal(t, "exec 5|", eventTexts(t, h.srv.Run(run), "message"), "an unprotected agent starts at the lower priority too")
}

func TestRunner_worktree(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	var confirmedEarly bool
	h.api.before = func(n int, _ string, _ hostapi.RunStateReq) {
		if n == 1 {
			_, err := os.Stat(filepath.Join(h.repo, ".desklet", "worktrees"))
			confirmedEarly = os.IsNotExist(err)
		}
	}

	r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{ID: "tsk_01ABCDEF", Title: "Fix the hero",
		Instruction: "#fake pwd"}}, true)
	waitRun(t, r)

	assert.True(t, confirmedEarly, "the confirm must reach Desklet before the worktree is made")
	v := h.srv.Run(run)
	assert.Equal(t, fakedesklet.RunFinished, v.State)
	assert.Equal(t, "desklet/fix-the-hero-ABCDEF", v.Branch)

	copyPath := filepath.Join(h.repo, ".desklet", "worktrees", "tsk_01ABCDEF")
	assert.Equal(t, copyPath, strings.ReplaceAll(eventTexts(t, v, "message"), "|", ""))
	agentPID(t, copyPath)
	assert.Contains(t, eventTexts(t, v, "status"), "Working aside: repo stays as it is until you put the changes in|")

	gittest.Run(t, copyPath, "checkout", "-q", "--detach")
	r, run = h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{ID: "tsk_01ABCDEF", Title: "Fix the hero",
		Instruction: "#fake say again"}}, true)
	waitRun(t, r)

	v = h.srv.Run(run)
	assert.Equal(t, fakedesklet.RunFinished, v.State, v.Error)
	assert.Equal(t, "desklet/fix-the-hero-ABCDEF", v.Branch, "a detached HEAD in the copy must not cost the task its branch")
}

func TestRunner_startBranch(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	gittest.Run(t, h.repo, "checkout", "-q", "-b", "feature")
	gittest.Write(t, h.repo, map[string]string{"feature.txt": "f\n"})
	tip := gittest.Commit(t, h.repo, "feature")
	gittest.Run(t, h.repo, "checkout", "-q", "master")
	gittest.Write(t, h.repo, map[string]string{"draft.txt": "d\n"})

	task := fakedesklet.StartTask{ID: "tsk_branch", Title: "Task", StartBranch: "feature",
		Instruction: "#fake write notes.txt from the agent\n#fake say done"}
	r, run := h.start(t, fakedesklet.StartRun{Task: task}, true)
	waitRun(t, r)

	v := h.srv.Run(run)
	require.Equal(t, fakedesklet.RunFinished, v.State, v.Error)
	copyPath := filepath.Join(h.repo, ".desklet", "worktrees", task.ID)
	assert.Equal(t, tip, gittest.Run(t, copyPath, "rev-parse", "HEAD"))
	assert.NoFileExists(t, filepath.Join(copyPath, "draft.txt"), "a branch start never brings the folder's own edits")
	w, ok, err := h.dir.LoadWorktree(task.ID)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "feature", w.BaseBranch)
	assert.False(t, w.Snapshot, "the task commit's parent is the branch tip itself")
	require.NotNil(t, v.Git)
	assert.Equal(t, "feature", v.Git.BaseBranch)

	gittest.Run(t, h.repo, "branch", "-D", "feature")
	task.Instruction = "#fake write more.txt again\n#fake say done"
	r, run = h.start(t, fakedesklet.StartRun{Task: task}, true)
	waitRun(t, r)
	v = h.srv.Run(run)
	require.Equal(t, fakedesklet.RunFinished, v.State, v.Error)
	require.NotNil(t, v.Git)
	assert.Equal(t, "feature", v.Git.BaseBranch, "a continued copy keeps the branch from its record")

	r, run = h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{ID: "tsk_gone", Title: "Task",
		StartBranch: "feature", Instruction: "#fake say done"}}, true)
	waitRun(t, r)
	v = h.srv.Run(run)
	assert.Equal(t, fakedesklet.RunFailed, v.State)
	assert.Equal(t, "The branch feature is not in repo on this computer.", v.Error)
	assert.NoDirExists(t, filepath.Join(h.repo, ".desklet", "worktrees", "tsk_gone"))
}

func TestRunner_oldGit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in git is a shell script")
	}
	git, err := exec.LookPath("git")
	require.NoError(t, err)
	h := newHarness(t)

	bin := t.TempDir()
	script := "#!/bin/sh\nfor last; do :; done\n" +
		"if [ \"$last\" = version ]; then echo 'git version 2.39.5'; exit 0; fi\nexec '" + git + "' \"$@\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	for _, copies := range []bool{true, false} {
		r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Work",
			Instruction: "#fake write agent.txt x\n#fake say done"}}, copies)
		waitRun(t, r)

		v := h.srv.Run(run)
		assert.Equal(t, fakedesklet.RunFailed, v.State, "copies %v", copies)
		assert.Equal(t, "Desklet needs git 2.43 or newer to run agents in a git folder.", v.Error)
		assert.NoFileExists(t, filepath.Join(h.repo, "agent.txt"), "the agent never started")
		assert.NoDirExists(t, filepath.Join(h.repo, ".desklet", "worktrees"), "no copy was made")
	}
}

func TestRunner_question(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Ask",
		Instruction: "#fake mcp post_message {\"kind\":\"question\"}"}}, false)

	require.Eventually(t, func() bool {
		v := h.srv.Run(run)
		return v.State == fakedesklet.RunWaiting && len(statePosts(t, v)) == 3
	}, runWait, 10*time.Millisecond)
	assert.NotContains(t, routes(h.srv.Run(run)), "changes", "a question turn posts no changes and no report")

	h.srv.SendMessage(run, fakedesklet.Message{Text: "blue\n#fake say one"})
	h.srv.SendMessage(run, fakedesklet.Message{Text: "and big\n#fake say two"})
	h.deliver(t, r, run)
	waitRun(t, r)

	v := h.srv.Run(run)
	assert.Equal(t, fakedesklet.RunFinished, v.State)
	posts := statePosts(t, v)
	require.Len(t, posts, 5, "a probe after each turn, one reply prompt with both messages, then one finished")
	assert.Equal(t, "running", posts[2]["state"])
	assert.Equal(t, "finished", posts[4]["state"])
	assert.True(t, strings.HasSuffix(eventTexts(t, v, "message"), "|onetwo|"), eventTexts(t, v, "message"))
	assert.Contains(t, eventTexts(t, v, "status"), "Waiting for a reply|")
}

func TestRunner_questionAnsweredAtTurnEnd(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	ready := make(chan *runner, 1)
	h.api.before = func(n int, run string, _ hostapi.RunStateReq) {
		if n == 3 {
			h.srv.SendMessage(run, fakedesklet.Message{Text: "blue\n#fake say one"})
			h.deliver(t, <-ready, run)
		}
	}
	r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Ask",
		Instruction: "#fake mcp post_message {\"kind\":\"question\"}"}}, false)
	ready <- r
	waitRun(t, r)

	v := h.srv.Run(run)
	require.Equal(t, fakedesklet.RunFinished, v.State, v.Error)
	assert.True(t, strings.HasSuffix(eventTexts(t, v, "message"), "|one|"),
		"a reply that moves the run on before the turn's probe still reaches the agent: %s", eventTexts(t, v, "message"))
}

func TestRunner_resume(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		session     string
		flags       []string
		wantSession string
		wantStatus  string
		wantLogged  string
	}{
		{"resume when offered", "sess_prev", nil, "sess_prev", statusResumed, ""},
		{"load when only load is offered", "sess_prev", []string{"--no-resume"}, "sess_prev", statusResumed, ""},
		{"new when neither is offered", "sess_prev", []string{"--no-resume", "--no-load"}, "sess_1", statusNewSess, ""},
		{"new when the session id could be read as a flag", "--mcp-config=x", nil, "sess_1", statusNewSess, ""},
		{"new when the resume fails, and the log keeps only the error code", "sess_prev", []string{"-home-sessions"}, "",
			statusNewSess, "acp error -32602"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			var hostLog bytes.Buffer
			h.opts.Log = slog.New(slog.NewTextHandler(&hostLog, nil))
			r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Again", Instruction: "#fake say done"},
				Resume: &fakedesklet.StartResume{Session: tt.session}}, false, tt.flags...)
			waitRun(t, r)

			v := h.srv.Run(run)
			assert.Equal(t, fakedesklet.RunFinished, v.State)
			if tt.wantSession != "" {
				assert.Equal(t, tt.wantSession, v.SessionID)
			} else {
				assert.NotEqual(t, tt.session, v.SessionID)
			}
			assert.Contains(t, eventTexts(t, v, "status"), tt.wantStatus+"|")
			assert.NotContains(t, eventTexts(t, v, "message"), "earlier reply", "a load's replay is not posted")
			if tt.wantLogged != "" {
				assert.Contains(t, hostLog.String(), tt.wantLogged)
				assert.NotContains(t, hostLog.String(), "unknown session", "the agent's text stays out of host.log")
			}
		})
	}
}

func TestRunner_recovered(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		recovered   string
		flags       []string
		wantResumed bool
		wantPrompt  string
	}{
		{"a reopened session gets the short continue prompt", "restart", nil, true, promptContinue},
		{"a reopened session after a usage wait is told the usage is back", recoveredUsage, nil, true,
			promptAfterWait},
		{"a session that did not reopen gets the task again", "restart", []string{"--no-resume", "--no-load"}, false,
			"A task from"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			record := h.record(t)
			r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Again", Instruction: "#fake say done"},
				Resume: &fakedesklet.StartResume{Session: "sess_prev"}, Recovered: tt.recovered,
				FollowUp: &fakedesklet.FollowUp{Text: "#fake say the follow-up ran again", From: fakedesklet.From{Role: "owner"}},
			}, false, tt.flags...)
			waitRun(t, r)

			v := h.srv.Run(run)
			require.NotNil(t, v.Resumed, "the thread says whether the agent picked up where it left off")
			assert.Equal(t, tt.wantResumed, *v.Resumed)
			records := readRecords(t, record)
			require.NotEmpty(t, records)
			_, prompt, _ := strings.Cut(records[0], "\n\n")
			assert.True(t, strings.HasPrefix(prompt, tt.wantPrompt), "the follow-up already reached the agent once: %q",
				prompt)
		})
	}
}

func TestRunner_followUp(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	record := h.record(t)

	r, run := h.start(t, fakedesklet.StartRun{
		Task:     fakedesklet.StartTask{Title: "Colors", Instruction: "#fake say the first instruction ran again"},
		Resume:   &fakedesklet.StartResume{Session: "sess_prev"},
		Returned: &fakedesklet.StartComment{Comment: "Now blue.\n#fake say Blue it is."},
		FollowUp: &fakedesklet.FollowUp{Text: "Now blue.\n#fake say Blue it is.",
			From: fakedesklet.From{Role: "owner", Name: "Ann"}, Attachments: []string{"itm_9"}},
	}, false)
	waitRun(t, r)

	v := h.srv.Run(run)
	assert.Equal(t, fakedesklet.RunFinished, v.State)
	assert.Equal(t, "sess_prev", v.SessionID)
	assert.Equal(t, "Blue it is.", v.Answer)
	assert.Equal(t, []string{"call: resume\nmode: default\nset: model=default effort=default\n\n" +
		"\"Ann\" (owner) wrote:\n  Now blue.\n  #fake say Blue it is.\n" +
		"Attachments: itm_9\n\n" + fmt.Sprintf(promptCwd, h.repo)}, readRecords(t, record),
		"the resumed session gets the person's message and its folder, not the task again")
}

func TestRunner_ownFolder(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		own     bool
		session string
	}{
		{name: "a new session in the own folder", own: true},
		{name: "a continued session in the own folder", own: true, session: "sess_prev"},
		{name: "a new session in a project folder"},
		{name: "a continued session in a project folder", session: "sess_prev"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			record := h.record(t)
			h.git = false
			h.own = tt.own
			h.repo = filepath.Join(t.TempDir(), "Desklet")
			if !tt.own {
				require.NoError(t, os.Mkdir(h.repo, 0o700))
			}

			st := fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Ask", Instruction: "#fake say done"}}
			if tt.session != "" {
				st.Resume = &fakedesklet.StartResume{Session: tt.session}
				st.FollowUp = &fakedesklet.FollowUp{Text: "#fake say done", From: fakedesklet.From{Role: "owner"}}
			}
			r, run := h.start(t, st, false)
			waitRun(t, r)
			v := h.srv.Run(run)
			require.Equal(t, fakedesklet.RunFinished, v.State, "a run makes the own folder when it is gone: %s", v.Error)

			records := readRecords(t, record)
			require.NotEmpty(t, records)
			assert.Equal(t, tt.own, strings.Contains(records[0], promptOwnFolder))
			assert.Equal(t, tt.session != "", strings.Contains(records[0], fmt.Sprintf(promptCwd, h.repo)))
		})
	}
}

func TestRunner_copyPrompt(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		copy bool
	}{
		{name: "a copy run proposes instead of committing", copy: true},
		{name: "an in-place run has no proposal to make"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			record := h.record(t)
			r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Fix",
				Instruction: "#fake edit a.txt one\n#fake then say " + goodReport}}, tt.copy)
			waitRun(t, r)
			require.Equal(t, fakedesklet.RunFinished, h.srv.Run(run).State)

			prompts := readRecords(t, record)
			require.NotEmpty(t, prompts)
			if !tt.copy {
				assert.NotContains(t, prompts[0], "propose_commit")
				return
			}
			assert.Contains(t, prompts[0], fmt.Sprintf(promptCopy, r.rec.Branch)+"\n"+promptTarget)
			assert.Contains(t, prompts[0], "on Desklet's branch desklet/fix-", "the agent learns which branch is its own")
			assert.Contains(t, prompts[0], "Never check out, switch, create, reset, rebase or delete branches")
			assert.Contains(t, prompts[0], "A target must contain the starting commit",
				"a target from another base would be refused at the merge")
			require.Len(t, prompts, 2, "the work turn, then the report pass")
			assert.NotContains(t, prompts[1], "pull_request", "a hosted run never opens a pull request itself")
		})
	}
}

func TestRunner_modelAndEffort(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		options    map[string]any
		resume     bool
		prefs      runtimes.Prefs
		wantSet    string
		wantStatus string
		wantError  string
	}{
		{name: "a model and a level it offers after the switch", options: map[string]any{"model": "smart", "effort": "high"},
			wantSet: "model=smart effort=high", wantStatus: "Model: Smart, effort: High"},
		{name: "a level the model does not offer", options: map[string]any{"effort": "high"},
			wantError: "Fake agent could not set the effort high: it is not offered."},
		{name: "a model it does not offer is never sent", options: map[string]any{"model": "slow"},
			wantError: "Fake agent could not switch to the model slow: it is not offered."},
		{name: "no options on a fresh session send nothing", wantStatus: "Model: Fast, effort: Default"},
		{name: "no options on a resumed session send the defaults", resume: true,
			wantSet: "model=default effort=default", wantStatus: "Model: Fast, effort: Default"},
		{name: "a resumed session on Default keeps the person's own model", resume: true, prefs: runtimes.Prefs{Model: "smart"},
			wantSet: "effort=default", wantStatus: "Model: Fast, effort: Default"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			record := h.record(t)
			rt := h.runtime(t)
			rt.Prefs = tt.prefs
			h.rt = &rt
			start := fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Try", Instruction: "#fake say done"},
				Agent: fakedesklet.StartAgent{Options: tt.options}}
			if tt.resume {
				start.Resume = &fakedesklet.StartResume{Session: "sess_prev"}
			}
			r, run := h.start(t, start, false)
			waitRun(t, r)

			v := h.srv.Run(run)
			assert.Equal(t, tt.wantError, v.Error)
			if tt.wantError != "" {
				return
			}
			require.Equal(t, fakedesklet.RunFinished, v.State)
			assert.Contains(t, readRecords(t, record)[0], "\nset: "+tt.wantSet+"\n\n")
			assert.Contains(t, eventTexts(t, v, "status"), "|"+tt.wantStatus+"|")
		})
	}
}

func TestRunner_recordNotSaved(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("a read-only folder does not stop writes on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("a read-only folder does not stop writes by root")
	}
	h := newHarness(t)
	runs := filepath.Join(h.dir.Root(), "runs")
	require.NoError(t, os.Chmod(runs, 0o500))
	t.Cleanup(func() { _ = os.Chmod(runs, 0o700) })

	started := make(chan *runner, 1)
	aliveAtPost := make(chan bool, 1)
	h.api.before = func(_ int, _ string, req hostapi.RunStateReq) {
		if req.State == stateFailed {
			_, err := proc.Identity((<-started).proc.Record().PID)
			aliveAtPost <- err == nil
		}
	}
	r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Work", Instruction: "#fake say done"}},
		false, "--linger")
	started <- r
	waitRun(t, r)

	select {
	case alive := <-aliveAtPost:
		assert.False(t, alive, "an agent whose pid is not saved must not outlive the failure post")
	case <-time.After(runWait):
		t.Fatal("the run never posted its failure")
	}
	v := h.srv.Run(run)
	assert.Equal(t, fakedesklet.RunFailed, v.State)
	assert.True(t, strings.HasPrefix(v.Error, "Fake agent could not start: save the run record:"), v.Error)
}

func TestRunner_failures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		flags       []string
		instruction string
		options     map[string]any
		timeout     time.Duration
		wantState   string
		wantError   string
		wantEvent   string
		unlogged    string
	}{
		{name: "not signed in", flags: []string{"--auth-required"}, wantState: fakedesklet.RunFailed,
			wantError: "Sign in to Fake agent: run `desklet host login fake` in a terminal on Mac."},
		{name: "another protocol", flags: []string{"--protocol", "2"}, wantState: fakedesklet.RunFailed,
			wantError: "Fake agent speaks ACP version 2; this Desklet supports version 1."},
		{name: "no HTTP MCP", flags: []string{"--no-http"}, wantState: fakedesklet.RunFailed,
			wantError: "Fake agent cannot connect to Desklet (no HTTP MCP support)."},
		{name: "start timeout", flags: []string{"--sleep"}, timeout: 300 * time.Millisecond, wantState: fakedesklet.RunFailed,
			wantError: "Fake agent did not start within 2 minutes."},
		{name: "refusal", instruction: "#fake stop refusal", wantState: fakedesklet.RunFailed,
			wantError: "Fake agent declined the task."},
		{name: "unexpected cancelled", instruction: "#fake stop cancelled", wantState: fakedesklet.RunFailed,
			wantError: "Fake agent stopped the turn."},
		{name: "an RPC error is posted but not logged", instruction: "#fake fail agent-secret-text",
			wantState: fakedesklet.RunFailed, wantError: "Fake agent reported an error: agent-secret-text.",
			unlogged: "agent-secret-text"},
		{name: "exit", instruction: "#fake exit 3", wantState: fakedesklet.RunFailed,
			wantError: "Fake agent stopped unexpectedly (exit code 3). See `desklet host logs --run %s`."},
		{name: "max_tokens finishes with an error event", instruction: "#fake stop max_tokens",
			wantState: fakedesklet.RunFinished, wantEvent: "Fake agent ended the turn at its token limit."},
		{name: "a session id it cannot use", flags: []string{"--session-id", "../x"}, wantState: fakedesklet.RunFailed,
			wantError: "Fake agent answered with a session id Desklet cannot use."},
		{name: "a mode the agent does not offer", options: map[string]any{"mode": "acceptEdits"},
			wantState: fakedesklet.RunFailed, wantError: "Fake agent could not switch to the mode acceptEdits: it is not offered."},
		{name: "a failure text over the server limit is cut", options: map[string]any{"mode": strings.Repeat("m", 3000)},
			wantState: fakedesklet.RunFailed,
			wantError: clip("The agent's settings are not valid: Fake agent does not allow the mode "+strings.Repeat("m", 3000), 2000)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			if tt.timeout > 0 {
				h.opts.StartTimeout = tt.timeout
			}
			var hostLog bytes.Buffer
			h.opts.Log = slog.New(slog.NewTextHandler(&hostLog, nil))
			r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Try",
				Instruction: tt.instruction}, Agent: fakedesklet.StartAgent{Options: tt.options}}, false, tt.flags...)
			waitRun(t, r)

			v := h.srv.Run(run)
			assert.Equal(t, tt.wantState, v.State)
			if strings.Contains(tt.wantError, "%s") {
				tt.wantError = fmt.Sprintf(tt.wantError, run)
			}
			assert.Equal(t, tt.wantError, v.Error)
			if tt.wantEvent != "" {
				assert.Contains(t, eventTexts(t, v, "error"), tt.wantEvent+"|")
			}
			if tt.unlogged != "" {
				assert.Contains(t, hostLog.String(), "Fake agent reported an error")
				assert.NotContains(t, hostLog.String(), tt.unlogged)
			}
		})
	}
}

func TestRunner_usageLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		instruction string
		wantKind    string
		wantReset   time.Time
	}{
		{"the program's last message names the limit and its reset",
			"#fake say Claude AI usage limit reached|1795860000", kindUsageLimit, time.Unix(1795860000, 0)},
		{"the program's error names the limit without a reset", "#fake fail You've reached your usage limit.",
			kindUsageLimit, time.Time{}},
		{"a long message that mentions a limit is the agent's work", "#fake say " + strings.Repeat("x ", 300) +
			"You've reached your usage limit.", "", time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			var hostLog bytes.Buffer
			h.opts.Log = slog.New(slog.NewTextHandler(&hostLog, nil))
			r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Try",
				Instruction: tt.instruction}}, false)
			waitRun(t, r)

			v := h.srv.Run(run)
			assert.Equal(t, tt.wantKind, v.ErrorKind)
			assert.True(t, tt.wantReset.Equal(v.LimitResetAt), "want %v, got %v", tt.wantReset, v.LimitResetAt)
			if tt.wantKind != "" {
				assert.Equal(t, fakedesklet.RunFailed, v.State)
				assert.Equal(t, "Fake agent is out of usage.", v.Error)
				assert.NotContains(t, hostLog.String(), "usage limit reached|", "the vendor's words stay out of host.log")
				assert.NotContains(t, hostLog.String(), "You've reached")
			}
		})
	}
}

func TestRunner_unreportedEnd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		instruction string
		refuse      string
	}{
		{name: "a failure", instruction: "#fake stop refusal", refuse: stateFailed},
		{name: "a finish", instruction: "#fake say done", refuse: stateFinished},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.api.refuse = tt.refuse
			r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Try",
				Instruction: tt.instruction}}, false)
			waitRun(t, r)

			runs, err := h.dir.Runs()
			require.NoError(t, err)
			require.Len(t, runs, 1, "the record stays for Reconcile to report the end Desklet never took")
			assert.Equal(t, run, runs[0].Run)
		})
	}
}

func TestRunner_terminalAnswer(t *testing.T) {
	t.Parallel()

	t.Run("to the confirm: nothing starts", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		h.api.before = func(n int, run string, _ hostapi.RunStateReq) {
			if n == 1 {
				h.srv.CancelRun(run)
			}
		}
		r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Late"}}, true)
		waitRun(t, r)

		assert.Equal(t, fakedesklet.RunCanceled, h.srv.Run(run).State)
		assert.Len(t, statePosts(t, h.srv.Run(run)), 1)
		assert.NoDirExists(t, filepath.Join(h.repo, ".desklet"))
		fake, err := os.ReadDir(filepath.Join(h.repo, ".fakeacp"))
		require.NoError(t, err)
		assert.Len(t, fake, 1, "only the harness's own file")
	})

	t.Run("to the session post: the agent is stopped", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		h.api.before = func(n int, run string, _ hostapi.RunStateReq) {
			if n == 2 {
				h.srv.CancelRun(run)
			}
		}
		r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Late", Instruction: "#fake say hi"}}, false)
		waitRun(t, r)

		v := h.srv.Run(run)
		assert.Equal(t, fakedesklet.RunCanceled, v.State)
		assert.Len(t, statePosts(t, v), 2, "no prompt and no finished after a terminal answer")
		_, err := proc.Identity(agentPID(t, h.repo))
		require.Error(t, err)
	})
}

func TestRunner_thoughtsNeverLeave(t *testing.T) {
	t.Parallel()

	const marker = "SECRET-THOUGHT-7f3a"
	h := newHarness(t)
	var hostLog bytes.Buffer
	h.opts.Log = slog.New(slog.NewTextHandler(&hostLog, &slog.HandlerOptions{Level: slog.LevelDebug}))

	r, run := h.start(t, fakedesklet.StartRun{Task: fakedesklet.StartTask{Title: "Think",
		Instruction: "#fake think " + marker + "\n#fake say done"}}, false)
	waitRun(t, r)

	v := h.srv.Run(run)
	require.Equal(t, fakedesklet.RunFinished, v.State)
	assert.Equal(t, "done|", eventTexts(t, v, "message"))
	for _, p := range v.Posts {
		assert.NotContains(t, string(p.Body), marker, p.Route)
	}
	assert.Empty(t, v.Requests)
	assert.NotContains(t, hostLog.String(), marker)
}

func TestRunner_stopBlockedCancel(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	r := newRunner(h.opts, hostapi.Start{Run: "run_stuck"}, runFolder{}, runtimes.Detected{}, hoststate.Run{})
	agentOut, _ := io.Pipe()
	stdinR, stdin := io.Pipe()
	t.Cleanup(func() {
		_ = agentOut.Close()
		_ = stdinR.Close()
	})
	r.conn = acp.New(agentOut, stdin, r, nil)
	r.inTurn.Store(true)

	go r.stop("", 50*time.Millisecond, 0)
	select {
	case <-r.agentCtx.Done():
	case <-time.After(runWait):
		t.Fatal("an agent that does not read its input was never stopped")
	}
}
