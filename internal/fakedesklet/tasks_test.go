package fakedesklet

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type delivery struct {
	Tasks    []Task        `json:"tasks"`
	Messages []TaskMessage `json:"messages"`
	Current  *Task         `json:"current"`
}

func (d delivery) taskIDs() []string {
	ids := make([]string, 0, len(d.Tasks))
	for _, t := range d.Tasks {
		ids = append(ids, t.ID)
	}
	return ids
}

func TestServer_tasks(t *testing.T) {
	s := New(t, Opts{})
	a, _ := s.IssueTokens(ModeAppend)
	b, _ := s.IssueTokens(ModeRead)
	doc := s.AddItem(Item{Title: "spec"})
	out := s.AddItem(Item{Title: "result"})
	reviewed := s.AddTask(Task{Title: "Review me", Review: true, Inputs: []string{doc.ID}})
	direct := s.AddTask(Task{Title: "Just answer"})
	tasksURL := s.URL() + APIPrefix + "/tasks/"

	var d delivery
	require.Equal(t, http.StatusOK, get(t, tasksURL+"wait?wait=0", a, &d))
	assert.Equal(t, []string{reviewed.ID, direct.ID}, d.taskIDs())
	assert.Nil(t, d.Current)

	var take struct {
		RunID   string `json:"runId"`
		Attempt int    `json:"attempt"`
	}
	require.Equal(t, http.StatusOK, postJSON(t, tasksURL+reviewed.ID+"/take", a, "", &take))
	assert.Equal(t, 1, take.Attempt)
	runID := take.RunID
	require.Equal(t, http.StatusOK, postJSON(t, tasksURL+reviewed.ID+"/take", a, "", &take))
	assert.Equal(t, runID, take.RunID, "taking the own task again returns the same run")

	var apiErr struct {
		Code int `json:"code"`
	}
	assert.Equal(t, http.StatusConflict, postJSON(t, tasksURL+reviewed.ID+"/take", b, "", &apiErr))
	assert.Equal(t, 25, apiErr.Code)
	assert.Equal(t, http.StatusConflict, postJSON(t, tasksURL+direct.ID+"/take", a, "", &apiErr))
	assert.Equal(t, 26, apiErr.Code)
	assert.Equal(t, http.StatusConflict, postJSON(t, tasksURL+reviewed.ID+"/messages", b,
		`{"kind":"message","text":"hi"}`, &apiErr), "posting needs the caller's own active run")

	d = delivery{}
	require.Equal(t, http.StatusOK, get(t, tasksURL+"wait?wait=0", a, &d))
	assert.Empty(t, d.Tasks, "a busy agent gets no offers")
	require.NotNil(t, d.Current)
	assert.Equal(t, reviewed.ID, d.Current.ID)

	var post struct {
		Message TaskMessage `json:"message"`
		State   string      `json:"state"`
	}
	require.Equal(t, http.StatusCreated, postJSON(t, tasksURL+reviewed.ID+"/messages", a,
		`{"kind":"question","text":"Which branch?"}`, &post))
	assert.Equal(t, "waiting", post.State)
	assert.Equal(t, "agent", post.Message.From.Role)

	guestMsg := s.AddTaskMessage(reviewed.ID, Party{Type: "human", Role: "guest", Name: "Bob"}, "answer", "main")
	d = delivery{}
	require.Equal(t, http.StatusOK, get(t, tasksURL+"wait?wait=0", a, &d))
	require.Len(t, d.Messages, 1)
	assert.Equal(t, guestMsg, d.Messages[0].ID)
	assert.Equal(t, "guest", d.Messages[0].From.Role)
	d = delivery{}
	require.Equal(t, http.StatusOK, get(t, tasksURL+"wait?wait=0", a, &d))
	assert.Empty(t, d.Messages, "a message is delivered once")
	got, _ := s.Task(reviewed.ID)
	assert.Equal(t, "running", got.State, "a person's message resumes a waiting task")

	var status struct {
		Status Status `json:"status"`
	}
	require.Equal(t, http.StatusOK, postJSON(t, s.URL()+APIPrefix+"/status", a,
		`{"state":"working","text":"on it","taskId":"`+reviewed.ID+`"}`, &status))
	assert.Equal(t, ptr(reviewed.ID), s.LastStatus().TaskID)
	assert.Equal(t, ptr(doc.ID), s.LastStatus().ItemID, "the item defaults to the task's first input")

	var done struct {
		State string `json:"state"`
	}
	completeBody := `{"outputs":["` + out.ID + `"]}`
	require.Equal(t, http.StatusOK, postJSON(t, tasksURL+reviewed.ID+"/complete", a, completeBody, &done))
	assert.Equal(t, "review", done.State)
	got, _ = s.Task(reviewed.ID)
	assert.Equal(t, []string{out.ID}, got.Outputs)
	require.Equal(t, http.StatusOK, postJSON(t, tasksURL+reviewed.ID+"/complete", a, completeBody, &done),
		"a repeated complete with the same outputs succeeds")
	assert.Equal(t, http.StatusConflict, postJSON(t, tasksURL+reviewed.ID+"/complete", a, `{"outputs":[]}`, &apiErr))

	require.Equal(t, http.StatusOK, postJSON(t, tasksURL+direct.ID+"/take", b, "", &take))
	require.Equal(t, http.StatusCreated, postJSON(t, tasksURL+direct.ID+"/messages", b,
		`{"kind":"answer","text":"42"}`, &post))
	assert.Equal(t, "done", post.State, "an answer finishes a task without review")

	var list struct {
		Tasks []Task `json:"tasks"`
	}
	require.Equal(t, http.StatusOK, get(t, s.URL()+APIPrefix+"/tasks?state=closed", a, &list))
	require.Len(t, list.Tasks, 1)
	assert.Equal(t, direct.ID, list.Tasks[0].ID)
}

func TestServer_waitTasksWakes(t *testing.T) {
	s := New(t, Opts{})
	access, _ := s.IssueTokens(ModeAppend)

	go func() {
		waitForRequest(t, s, APIPrefix+"/tasks/wait", 1)
		s.AddTask(Task{Title: "Late"})
	}()
	var d delivery
	require.Equal(t, http.StatusOK, get(t, s.URL()+APIPrefix+"/tasks/wait?wait=45", access, &d))
	require.Len(t, d.Tasks, 1)
	assert.Equal(t, "Late", d.Tasks[0].Title)
}
