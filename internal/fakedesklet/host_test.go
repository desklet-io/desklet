package fakedesklet

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const validState = `{"name":"Mac","platform":"macos","os_version":"macOS 27.0","app_version":"1.0.0",
"protection":"seatbelt","network":"model","max_runs":2,
"runtimes":[{"id":"claude","name":"Claude Code","version":"2.1","signed_in":true,"protection":"seatbelt"}],
"folders":[{"path":"~/src/app","label":"app","git":true,"worktrees":true,"deliver":"pr"}]}`

func TestServer_hostDeviceFlow(t *testing.T) {
	s := New(t, Opts{})

	var bad map[string]any
	status := postForm(t, s.URL()+"/oauth/device_authorization",
		url.Values{"client_id": {ClientID}, "scope": {"admin"}}, &bad)
	require.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, "invalid_scope", bad["error"])

	connect := func() (access, refresh string) {
		var dc map[string]any
		require.Equal(t, http.StatusOK, postForm(t, s.URL()+"/oauth/device_authorization",
			url.Values{"client_id": {ClientID}, "scope": {HostScope}}, &dc))
		var tok map[string]any
		require.Equal(t, http.StatusOK, postForm(t, s.URL()+"/oauth/token", url.Values{
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
			"device_code": {dc["device_code"].(string)},
			"client_id":   {ClientID},
		}, &tok))
		assert.Equal(t, HostScope, tok["scope"])
		return tok["access_token"].(string), tok["refresh_token"].(string)
	}

	access, refresh := connect()
	first := s.HostID()
	assert.Equal(t, http.StatusUnauthorized, get(t, s.URL()+APIPrefix+"/desks", access, nil))
	require.Equal(t, http.StatusOK, hostCall(t, http.MethodPut, s.URL()+HostPrefix+"/state", access, validState, nil))
	s.StartRun(StartRun{})
	assert.Equal(t, int64(1), s.Commands()[0].Seq)

	var rotated map[string]any
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {ClientID}}
	require.Equal(t, http.StatusOK, postForm(t, s.URL()+"/oauth/token", form, &rotated))
	assert.Equal(t, HostScope, rotated["scope"])
	access = rotated["access_token"].(string)
	assert.Equal(t, http.StatusOK, get(t, s.URL()+HostPrefix+"/sync", access, nil))

	revoke := url.Values{"token": {rotated["refresh_token"].(string)}, "client_id": {ClientID}}
	require.Equal(t, http.StatusOK, postForm(t, s.URL()+"/oauth/revoke", revoke, nil))
	assert.Equal(t, http.StatusUnauthorized, get(t, s.URL()+HostPrefix+"/sync", access, nil))

	access, _ = connect()
	assert.NotEqual(t, first, s.HostID())
	assert.Empty(t, s.Commands())
	require.Equal(t, http.StatusOK, hostCall(t, http.MethodPut, s.URL()+HostPrefix+"/state", access, validState, nil))
	s.StartRun(StartRun{})
	assert.Equal(t, int64(1), s.Commands()[0].Seq)
}

func TestServer_gateway(t *testing.T) {
	var calls int
	s := New(t, Opts{MCP: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusOK)
	})})
	access, _ := s.IssueHostTokens()
	require.Equal(t, http.StatusOK, hostCall(t, http.MethodPut, s.URL()+HostPrefix+"/state", access, validState, nil))
	runID := s.StartRun(StartRun{})
	ended := s.StartRun(StartRun{})
	s.CancelRun(ended)
	other, _ := s.IssueHostTokens()

	tests := []struct {
		name, token, run string
		status           int
	}{
		{name: "an active run of the host", token: access, run: runID, status: http.StatusOK},
		{name: "another host's run", token: other, run: runID, status: http.StatusNotFound},
		{name: "an unknown run", token: access, run: "run_404", status: http.StatusNotFound},
		{name: "an ended run", token: access, run: ended, status: http.StatusConflict},
		{name: "no host bearer", run: runID, status: http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hdr := map[string]string{RunHeader: tt.run}
			assert.Equal(t, tt.status, hostCall(t, http.MethodPost, s.URL()+"/mcp", tt.token, `{}`, nil, hdr))
		})
	}
	assert.Equal(t, 1, calls)
	reqs := s.Requests()
	assert.Equal(t, runID, reqs[len(reqs)-1].Run)
}

func hostWithRun(t *testing.T) (s *Server, access, runID string) {
	t.Helper()
	s = New(t, Opts{})
	access, _ = s.IssueHostTokens()
	require.Equal(t, http.StatusOK, hostCall(t, http.MethodPut, s.URL()+HostPrefix+"/state", access, validState, nil))
	runID = s.StartRun(StartRun{})
	return s, access, runID
}

func confirmed(s *Server, runID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs[runID].State = RunRunning
}

func waiting(s *Server, runID string) {
	confirmed(s, runID)
	s.QuestionPending(runID)
}

func canceled(s *Server, runID string) { s.CancelRun(runID) }

func withRequest(s *Server, runID string) {
	waiting(s, runID)
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.runs[runID]
	r.Requests = append(r.Requests, RunRequest{ID: "req_1", Ref: "p1", State: RequestPending})
}

type syncAnswer struct {
	status   int
	Commands []Command `json:"commands"`
	Cursor   int64     `json:"cursor"`
}

const testSession = "0000000000000000001-test"

func syncGet(t *testing.T, s *Server, access, cursor, wait string) syncAnswer {
	t.Helper()
	var res syncAnswer
	res.status = get(t, s.URL()+HostPrefix+"/sync?cursor="+cursor+"&wait="+wait, access, &res)
	return res
}

func waitForRequest(t *testing.T, s *Server, path string, n int) {
	t.Helper()
	require.Eventually(t, func() bool { return countRequests(s, path) >= n }, time.Minute, time.Millisecond)
}

func countRequests(s *Server, path string) int {
	n := 0
	for _, r := range s.Requests() {
		if r.Path == path {
			n++
		}
	}
	return n
}

func hostCall(t *testing.T, method, u, token, body string, out any, headers ...map[string]string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, u, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(SessionHeader, testSession)
	}
	for _, h := range headers {
		for k, v := range h {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	decode(t, resp, out)
	return resp.StatusCode
}
