package fakedesklet

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServer_runState(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(s *Server, runID string)
		body   string
		status int
		answer string
		state  string
		check  func(t *testing.T, v RunView)
	}{
		{name: "confirm", body: `{"state":"running"}`, answer: RunRunning, state: RunRunning},
		{name: "running on waiting writes the fields", setup: waiting, answer: RunWaiting, state: RunWaiting,
			body: `{"state":"running","runtime_session_id":"ses_1","branch":"desklet/fix-1"}`,
			check: func(t *testing.T, v RunView) {
				assert.Equal(t, "ses_1", v.SessionID)
				assert.Equal(t, "desklet/fix-1", v.Branch)
			}},
		{name: "finish", setup: confirmed, body: `{"state":"finished","usage":{"used":5}}`,
			answer: RunFinished, state: RunFinished},
		{name: "finish while a question waits", setup: waiting, body: `{"state":"finished"}`,
			answer: RunWaiting, state: RunWaiting},
		{name: "finish with a pending request", setup: withRequest, body: `{"state":"finished"}`,
			answer: RunFinished, state: RunFinished,
			check: func(t *testing.T, v RunView) { assert.Equal(t, RequestExpired, v.Requests[0].State) }},
		{name: "fail", body: `{"state":"failed","error":"no folder"}`, answer: RunFailed, state: RunFailed},
		{name: "terminal is a no-op", setup: canceled, body: `{"state":"finished","branch":"b"}`,
			answer: RunCanceled, state: RunCanceled,
			check: func(t *testing.T, v RunView) { assert.Empty(t, v.Branch) }},
		{name: "fail without error", body: `{"state":"failed"}`, status: http.StatusBadRequest, state: RunStarting},
		{name: "error on finish", body: `{"state":"finished","error":"x"}`, status: http.StatusBadRequest,
			state: RunStarting},
		{name: "unknown state", body: `{"state":"waiting"}`, status: http.StatusBadRequest, state: RunStarting},
		{name: "usage not an object", body: `{"state":"running","usage":[1]}`, status: http.StatusBadRequest,
			state: RunStarting},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, access, runID := hostWithRun(t)
			if tt.setup != nil {
				tt.setup(s, runID)
			}

			var res struct{ State string }
			status := hostCall(t, http.MethodPost, s.URL()+HostPrefix+"/runs/"+runID+"/state", access, tt.body, &res)
			if tt.status == 0 {
				tt.status = http.StatusOK
			}
			require.Equal(t, tt.status, status)
			assert.Equal(t, tt.answer, res.State)

			v := s.Run(runID)
			assert.Equal(t, tt.state, v.State)
			if tt.check != nil {
				tt.check(t, v)
			}
		})
	}

	t.Run("a run of another host is 404", func(t *testing.T) {
		s, _, runID := hostWithRun(t)
		other, _ := s.IssueHostTokens()
		assert.Equal(t, http.StatusNotFound, hostCall(t, http.MethodPost, s.URL()+HostPrefix+"/runs/"+runID+"/state",
			other, `{"state":"running"}`, nil))
	})
}

func TestServer_runEvents(t *testing.T) {
	s, access, runID := hostWithRun(t)
	u := s.URL() + HostPrefix + "/runs/" + runID + "/events"
	at := time.Now().UTC().Format(time.RFC3339Nano)
	batch := `{"events":[{"seq":1,"kind":"message","payload":{"id":"m1","text":"hi"},"at":"` + at + `"},` +
		`{"seq":2,"kind":"thought","payload":{"text":"x"},"at":"` + at + `"}]}`

	var res struct{ Stored, Dropped int }
	require.Equal(t, http.StatusOK, hostCall(t, http.MethodPost, u, access, batch, &res))
	assert.Equal(t, 1, res.Stored)
	assert.Equal(t, 1, res.Dropped)

	res.Stored, res.Dropped = 0, 0
	require.Equal(t, http.StatusOK, hostCall(t, http.MethodPost, u, access, batch, &res))
	assert.Equal(t, 0, res.Stored, "a seq is stored once")
	require.Len(t, s.Run(runID).Events, 1)
	assert.Equal(t, "message", s.Run(runID).Events[0].Kind)
	assert.Len(t, s.Run(runID).Posts, 2)

	notObject := `{"events":[{"seq":3,"kind":"message","payload":"hi","at":"` + at + `"}]}`
	assert.Equal(t, http.StatusBadRequest, hostCall(t, http.MethodPost, u, access, notObject, nil))

	reportRun := s.StartRun(StartRun{Agent: StartAgent{WorkLog: "report"}})
	res.Stored, res.Dropped = 0, 0
	require.Equal(t, http.StatusOK, hostCall(t, http.MethodPost, s.URL()+HostPrefix+"/runs/"+reportRun+"/events", access,
		batch, &res))
	assert.Equal(t, 0, res.Stored)
	assert.Equal(t, 2, res.Dropped)
	assert.Empty(t, s.Run(reportRun).Events)
}

func TestServer_runRequest(t *testing.T) {
	s, access, runID := hostWithRun(t)
	u := s.URL() + HostPrefix + "/runs/" + runID + "/requests"
	request := func(ref string) string {
		return `{"ref":"` + ref + `","kind":"permission","title":"Run tests",` +
			`"body":{"tool":"execute","options":[{"id":"o1","label":"Allow","kind":"allow_once"}]}}`
	}

	assert.Equal(t, http.StatusConflict, hostCall(t, http.MethodPost, u, access, request("p1"), nil),
		"a starting run takes no request")
	confirmed(s, runID)

	var first, again struct{ ID, State string }
	require.Equal(t, http.StatusOK, hostCall(t, http.MethodPost, u, access, request("p1"), &first))
	assert.Equal(t, RequestPending, first.State)
	require.Equal(t, http.StatusOK, hostCall(t, http.MethodPost, u, access, request("p1"), &again))
	assert.Equal(t, first, again, "a repeated ref answers the first request")
	assert.Equal(t, http.StatusConflict, hostCall(t, http.MethodPost, u, access, request("p2"), nil),
		"one pending request per run")

	noOptions := `{"ref":"p3","kind":"permission","title":"x","body":{"tool":"execute","options":[]}}`
	assert.Equal(t, http.StatusBadRequest, hostCall(t, http.MethodPost, u, access, noOptions, nil))

	s.Answer(runID, "p1", "o1", "")
	assert.Equal(t, RequestAnswered, s.Run(runID).Requests[0].State)
	cmd := s.Commands()[len(s.Commands())-1]
	assert.Equal(t, "answer", cmd.Kind)
	assert.JSONEq(t, `{"run":"`+runID+`","request":"`+first.ID+`","ref":"p1","answer":{"option":"o1"}}`,
		string(cmd.Payload))
	assert.Equal(t, http.StatusOK, hostCall(t, http.MethodPost, u, access, request("p2"), nil))
}
