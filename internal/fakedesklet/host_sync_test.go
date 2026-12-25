package fakedesklet

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServer_putState(t *testing.T) {
	s := New(t, Opts{})
	access, _ := s.IssueHostTokens()

	tests := []struct {
		name, from, to string
		status         int
	}{
		{name: "valid", status: http.StatusOK},
		{name: "empty name", from: `"name":"Mac"`, to: `"name":""`, status: http.StatusBadRequest},
		{name: "unknown platform", from: `"macos"`, to: `"beos"`, status: http.StatusBadRequest},
		{name: "unknown protection", from: `"protection":"seatbelt","network"`, to: `"protection":"jail","network"`,
			status: http.StatusBadRequest},
		{name: "unknown network", from: `"model"`, to: `"lan"`, status: http.StatusBadRequest},
		{name: "network absent", from: `"network":"model",`, to: ``, status: http.StatusOK},
		{name: "runtime protection none", from: `"seatbelt"}`, to: `"none"}`, status: http.StatusOK},
		{name: "runtime protection mismatch", from: `"seatbelt"}`, to: `"bwrap"}`, status: http.StatusBadRequest},
		{name: "duplicate runtime", from: `"runtimes":[`, status: http.StatusBadRequest,
			to: `"runtimes":[{"id":"claude","name":"Claude","version":"1","signed_in":false},`},
		{name: "max_runs 21", from: `"max_runs":2`, to: `"max_runs":21`, status: http.StatusBadRequest},
		{name: "empty label", from: `"label":"app"`, to: `"label":""`, status: http.StatusBadRequest},
		{name: "duplicate path", from: `"folders":[`, status: http.StatusBadRequest,
			to: `"folders":[{"path":"~/src/app","label":"x","git":false,"worktrees":false,"deliver":"pr"},`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := strings.Replace(validState, tt.from, tt.to, 1)
			assert.Equal(t, tt.status, hostCall(t, http.MethodPut, s.URL()+HostPrefix+"/state", access, body, nil))
		})
	}

	var res struct {
		Host    struct{ ID, Name string } `json:"host"`
		Folders []FolderRef               `json:"folders"`
	}
	require.Equal(t, http.StatusOK, hostCall(t, http.MethodPut, s.URL()+HostPrefix+"/state", access, validState, &res))
	assert.Equal(t, s.HostID(), res.Host.ID)
	assert.Equal(t, "Mac", res.Host.Name)
	require.Len(t, res.Folders, 1)
	assert.Equal(t, "~/src/app", res.Folders[0].Path)
	st := s.HostState()
	assert.Equal(t, "Mac", st.Name)
	assert.Equal(t, "model", st.Network)
	require.Len(t, st.Runtimes, 1)
	assert.Equal(t, "seatbelt", st.Runtimes[0].Protection)

	removed := strings.Replace(validState,
		`"folders":[{"path":"~/src/app","label":"app","git":true,"worktrees":true,"deliver":"pr"}]`, `"folders":[]`, 1)
	require.Equal(t, http.StatusOK, hostCall(t, http.MethodPut, s.URL()+HostPrefix+"/state", access, removed, nil))
	var back struct {
		Folders []FolderRef `json:"folders"`
	}
	require.Equal(t, http.StatusOK, hostCall(t, http.MethodPut, s.URL()+HostPrefix+"/state", access, validState, &back))
	assert.Equal(t, res.Folders, back.Folders, "a folder reported again keeps its fld_")
}

func TestServer_sync(t *testing.T) {
	s := New(t, Opts{})
	access, _ := s.IssueHostTokens()
	require.Equal(t, http.StatusOK, hostCall(t, http.MethodPut, s.URL()+HostPrefix+"/state", access, validState, nil))

	t.Run("bad wait", func(t *testing.T) {
		assert.Equal(t, http.StatusBadRequest, get(t, s.URL()+HostPrefix+"/sync?wait=46", access, nil))
	})

	t.Run("a waiting sync woken by a start", func(t *testing.T) {
		done := make(chan syncAnswer, 1)
		before := countRequests(s, HostPrefix+"/sync")
		go func() { done <- syncGet(t, s, access, "0", "45") }()
		waitForRequest(t, s, HostPrefix+"/sync", before+1)
		runID := s.StartRun(StartRun{Task: StartTask{Title: "Fix"}})

		res := <-done
		require.Equal(t, http.StatusOK, res.status)
		require.Len(t, res.Commands, 1)
		assert.Equal(t, "start", res.Commands[0].Kind)
		assert.Equal(t, runID, res.Commands[0].Run)
		assert.Equal(t, int64(1), res.Cursor)

		var st StartRun
		require.NoError(t, json.Unmarshal(res.Commands[0].Payload, &st))
		assert.Equal(t, "owner", st.Task.From.Role)
		assert.Equal(t, "full", st.Agent.WorkLog)
		assert.NotEmpty(t, st.Agent.Folder)
		assert.NotNil(t, st.Inputs)
	})

	t.Run("unacked commands come back until acked", func(t *testing.T) {
		assert.Len(t, syncGet(t, s, access, "0", "0").Commands, 1)
		assert.Empty(t, syncGet(t, s, access, "1", "0").Commands)

		require.Equal(t, http.StatusNoContent, hostCall(t, http.MethodPost, s.URL()+HostPrefix+"/commands/ack", access,
			`{"acks":[{"seq":1,"result":"applied"}]}`, nil))
		res := syncGet(t, s, access, "0", "0")
		assert.Empty(t, res.Commands)
		assert.Equal(t, int64(0), res.Cursor)
		assert.Equal(t, []int64{1}, s.Acks())
	})

	t.Run("a disconnect turns an open sync into 401", func(t *testing.T) {
		done := make(chan syncAnswer, 1)
		before := countRequests(s, HostPrefix+"/sync")
		go func() { done <- syncGet(t, s, access, "1", "45") }()
		waitForRequest(t, s, HostPrefix+"/sync", before+1)
		s.DisconnectHost()
		assert.Equal(t, http.StatusUnauthorized, (<-done).status)
	})
}
