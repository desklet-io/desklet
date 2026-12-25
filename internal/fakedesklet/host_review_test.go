package fakedesklet

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	validChanges = `{"base_revision":"abc","files":[{"path":"a.go","status":"modified","lines_added":2,"lines_removed":1,
"flags":["critical_path"]}],"signals":[{"kind":"critical_path","level":"deep","detail":"Changes a.go","paths":["a.go"]}]}`
	validReport = `{"schema":1,"asked":"Fix it","summary":"Fixed","outcome":"done"}`
)

func TestServer_runReview(t *testing.T) {
	type post struct{ method, route, body string }
	changes := post{http.MethodPost, "changes", validChanges}
	patch := post{http.MethodPut, "patch", "diff --git a/a.go b/a.go\n"}
	report := post{http.MethodPost, "report", validReport}

	tests := []struct {
		name   string
		setup  func(s *Server, runID string) string
		posts  []post
		status []int
		check  func(t *testing.T, v RunView)
	}{
		{name: "the first write wins", setup: same(confirmed),
			posts: []post{changes, {http.MethodPost, "changes", `{"files":[],"signals":[]}`}, patch, patch,
				report, {http.MethodPost, "report", `{"schema":1,"asked":"b","summary":"b","outcome":"partial"}`}},
			status: []int{200, 200, 204, 204, 200, 200},
			check: func(t *testing.T, v RunView) {
				assert.Equal(t, "abc", v.Base)
				assert.Equal(t, []RunFile{{Path: "a.go", Status: "modified", LinesAdded: 2, LinesRemoved: 1,
					Flags: []string{"critical_path"}}}, v.Files)
				assert.Equal(t, []RunSignal{{Kind: "critical_path", Level: "deep", Detail: "Changes a.go",
					Paths: []string{"a.go"}}}, v.Signals)
				assert.Equal(t, "diff --git a/a.go b/a.go\n", string(v.Patch))
				assert.JSONEq(t, validReport, string(v.Report))
				assert.NotEmpty(t, v.ReportID)
			}},
		{name: "a patch of another size is 409", setup: same(confirmed),
			posts: []post{patch, {http.MethodPut, "patch", "diff"}}, status: []int{204, 409}},
		{name: "a terminal run is 409, after the body checks", setup: same(canceled),
			posts:  []post{changes, {http.MethodPost, "changes", `{"files":[],"signals":[{"kind":"Bad"}]}`}, patch, report},
			status: []int{409, 400, 409, 409}},
		{name: "a refused run is 409", setup: func(s *Server, runID string) string {
			s.RefuseReview(runID)
			return runID
		}, posts: []post{changes, patch, report}, status: []int{409, 409, 409}},
		{name: "an ask run is 409", setup: askRun, posts: []post{changes, patch, report}, status: []int{409, 409, 409}},
		{name: "the caps", setup: same(confirmed), posts: []post{
			{http.MethodPost, "changes", `{"files":[{"path":"a","status":"copied"}],"signals":[]}`},
			{http.MethodPost, "changes", `{"files":[{"path":"a","status":"added","flags":["Critical"]}],"signals":[]}`},
			{http.MethodPost, "changes", `{"files":[],"signals":[{"kind":"x","level":"quick"}]}`},
			{http.MethodPost, "changes", `{"files":[],"signals":[{"kind":"x","detail":"` + strings.Repeat("é", 501) + `"}]}`},
			{http.MethodPut, "patch", ""},
			{http.MethodPost, "report", `{"schema":2,"asked":"a","summary":"s","outcome":"done"}`},
			{http.MethodPost, "report", `{"schema":1,"asked":"a","summary":"s","outcome":"maybe"}`},
		}, status: []int{400, 400, 400, 400, 400, 400, 400}},
		{name: "a report reject knob refuses once", setup: func(s *Server, runID string) string {
			confirmed(s, runID)
			s.ReportReject()
			return runID
		}, posts: []post{report, report}, status: []int{400, 200}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, access, runID := hostWithRun(t)
			runID = tt.setup(s, runID)

			for i, p := range tt.posts {
				u := s.URL() + HostPrefix + "/runs/" + runID + "/" + p.route
				assert.Equal(t, tt.status[i], hostCall(t, p.method, u, access, p.body, nil), "post %d", i)
			}
			if tt.check != nil {
				tt.check(t, s.Run(runID))
			}
		})
	}
}

func TestServer_AddAsk(t *testing.T) {
	s, access, workRun := hostWithRun(t)
	s.SetReturned("tsk_x", "", nil)
	require.Equal(t, http.StatusOK, hostCall(t, http.MethodPost, s.URL()+HostPrefix+"/runs/"+workRun+"/state", access,
		`{"state":"finished","runtime_session_id":"ses_1"}`, nil))

	askID := s.AddAsk(workRun, Remark{Text: "Why this way?"})
	cmds := s.Commands()
	cmd := cmds[len(cmds)-1]
	assert.Equal(t, "ask", cmd.Kind)
	assert.Equal(t, askID, cmd.Run)

	var payload map[string]any
	require.NoError(t, json.Unmarshal(cmd.Payload, &payload))
	agent := payload["agent"].(map[string]any)
	assert.NotContains(t, agent, "mode", "an ask is read-only and carries no mode")
	assert.Equal(t, map[string]any{"run": workRun, "attempt": 1.0}, payload["about"])
	assert.Equal(t, map[string]any{"session": "ses_1"}, payload["resume"])
	q := payload["question"].(map[string]any)
	assert.Regexp(t, `^rmk_`, q["id"])
	assert.Equal(t, "Why this way?", q["text"])
	assert.Equal(t, map[string]any{"role": "owner", "name": "Owner"}, q["from"])
	assert.Equal(t, map[string]any{"type": "report", "pointer": "/summary"}, q["anchor"])

	state := func(run, body string) (int, string) {
		var res struct{ State string }
		return hostCall(t, http.MethodPost, s.URL()+HostPrefix+"/runs/"+run+"/state", access, body, &res), res.State
	}

	status, _ := state(askID, `{"state":"running","answer":"Early"}`)
	assert.Equal(t, http.StatusBadRequest, status, "an answer comes only with finished")
	status, got := state(askID, `{"state":"finished","answer":"  Because the cache is per user.  "}`)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, RunFinished, got)
	assert.Equal(t, "Because the cache is per user.", s.Run(askID).Answer)
	assert.True(t, s.Run(askID).Ask)

	other := s.StartRun(StartRun{})
	status, _ = state(other, `{"state":"finished","answer":"The last message"}`)
	assert.Equal(t, http.StatusOK, status, "a work run finishes with its last message")
	assert.Equal(t, "The last message", s.Run(other).Answer)
}

func TestServer_SetReturned(t *testing.T) {
	s, _, _ := hostWithRun(t)
	anchor := json.RawMessage(`{"type":"lines","path":"a.go","side":"new","start":1,"end":2}`)
	s.SetReturned("tsk_r", "Add a test", []Remark{{ID: "rmk_1", Text: "Why?", Anchor: anchor,
		From: From{Role: "guest", Name: "Sam"}}, {ID: "rmk_2", Text: "And?", Anchor: anchor}})

	s.StartRun(StartRun{Task: StartTask{ID: "tsk_r"}})
	s.StartRun(StartRun{Task: StartTask{ID: "tsk_r"}})

	cmds := s.Commands()
	var first, second StartRun
	require.NoError(t, json.Unmarshal(cmds[len(cmds)-2].Payload, &first))
	require.NoError(t, json.Unmarshal(cmds[len(cmds)-1].Payload, &second))
	require.NotNil(t, first.Returned)
	assert.Equal(t, "Add a test", first.Returned.Comment)
	require.Len(t, first.Returned.Remarks, 2)
	assert.JSONEq(t, string(anchor), string(first.Returned.Remarks[0].Anchor))
	assert.Equal(t, From{Role: "guest", Name: "Sam"}, first.Returned.Remarks[0].From)
	assert.Equal(t, From{Role: "owner", Name: "Owner"}, first.Returned.Remarks[1].From, "a remark with no author is the owner's")
	assert.Nil(t, second.Returned, "returned goes with the next start only")
}

func askRun(s *Server, runID string) string {
	s.mu.Lock()
	s.runs[runID].State = RunFinished
	s.mu.Unlock()
	return s.AddAsk(runID, Remark{Text: "Why?"})
}

func same(f func(s *Server, runID string)) func(s *Server, runID string) string {
	return func(s *Server, runID string) string {
		f(s, runID)
		return runID
	}
}
