package agentapi

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const sampleTaskJSON = `{"id":"tsk_1","title":"Fix the login","state":"queued","desk":{"id":"dsk_1","name":"Inbox"},
"queue":{"id":"que_1","name":"Bugs"},"from":{"type":"human","role":"owner","id":"psn_1","name":"Ann"},
"createdAt":"2026-10-20T10:00:00Z","stateAt":"2026-10-20T10:00:00Z"}`

const sampleTaskMessageJSON = `{"id":"tmg_1","taskId":"tsk_1","from":{"type":"human","role":"owner","id":"psn_1",
"name":"Ann"},"kind":"message","text":"use the staging db","replyTo":null,
"attachments":[{"id":"itm_2","kind":"file","title":"dump.sql","contentType":"text/plain","size":12}],
"createdAt":"2026-10-20T10:05:00Z"}`

func sampleTask() Task {
	ts := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	return Task{
		ID: "tsk_1", Title: "Fix the login", State: "queued", Desk: TaskRef{ID: "dsk_1", Name: "Inbox"},
		Queue: &TaskRef{ID: "que_1", Name: "Bugs"},
		From:  Party{Type: "human", Role: "owner", ID: "psn_1", Name: "Ann"}, CreatedAt: ts, StateAt: ts,
	}
}

func sampleTaskMessage() TaskMessage {
	contentType, size := "text/plain", int64(12)
	return TaskMessage{
		ID: "tmg_1", TaskID: "tsk_1", From: Party{Type: "human", Role: "owner", ID: "psn_1", Name: "Ann"},
		Kind: "message", Text: "use the staging db",
		Attachments: []Attachment{{ID: "itm_2", Kind: "file", Title: "dump.sql", ContentType: &contentType, Size: &size}},
		CreatedAt:   time.Date(2026, 10, 20, 10, 5, 0, 0, time.UTC),
	}
}

func TestClient_taskEndpoints(t *testing.T) {
	ended := time.Date(2026, 10, 20, 11, 0, 0, 0, time.UTC)
	running := sampleTask()
	running.State = "running"
	shown := sampleTask()
	shown.Queue = nil

	tests := []struct {
		name      string
		call      func(ctx context.Context, c *Client) (any, error)
		method    string
		wantPath  string
		wantQuery string
		wantBody  string
		status    int
		resp      string
		want      any
	}{
		{
			name: "list with filters",
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.Tasks(ctx, TaskListParams{State: "all", Queue: "que_1", Limit: 10})
			},
			method: http.MethodGet, wantPath: "/api/agent/v1/tasks", wantQuery: "limit=10&queue=que_1&state=all",
			status: http.StatusOK, resp: `{"tasks":[` + sampleTaskJSON + `]}`, want: []Task{sampleTask()},
		},
		{
			name: "show pages back",
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.Task(ctx, "tsk_1", "tmg_9")
			},
			method: http.MethodGet, wantPath: "/api/agent/v1/tasks/tsk_1", wantQuery: "before=tmg_9",
			status: http.StatusOK,
			resp: `{"task":{"id":"tsk_1","title":"Fix the login","state":"queued","desk":{"id":"dsk_1","name":"Inbox"},
"queue":{"id":"que_1","name":"Bugs","instruction":"Reproduce first","references":[{"id":"itm_3","kind":"note","title":"Style"}]},
"from":{"type":"human","role":"owner","id":"psn_1","name":"Ann"},"createdAt":"2026-10-20T10:00:00Z",
"stateAt":"2026-10-20T10:00:00Z","instruction":"The login fails","inputs":[{"id":"itm_1","kind":"note","title":"t",
"changed":true}],"runs":[{"id":"run_1","agent":{"id":"agt_1","name":"Codex"},"attempt":1,"state":"failed",
"outputs":[],"startedAt":"2026-10-20T10:00:00Z","endedAt":"2026-10-20T11:00:00Z"}],
"decisions":[{"runId":"run_1","verdict":"retry","comment":"again","decidedAt":"2026-10-20T11:00:00Z"}],
"parent":{"id":"tsk_0"},"children":[{"id":"tsk_2","title":"Ask","state":"done","queue":null}]},
"messages":[` + sampleTaskMessageJSON + `],"hasMore":true}`,
			want: TaskThread{
				Task: TaskDetail{
					Task:        shown,
					Instruction: "The login fails",
					Queue: &TaskQueue{ID: "que_1", Name: "Bugs", Instruction: "Reproduce first",
						References: []TaskItem{{ID: "itm_3", Kind: "note", Title: "Style"}}},
					Inputs: []TaskInput{{TaskItem: TaskItem{ID: "itm_1", Kind: "note", Title: "t"}, Changed: true}},
					Runs: []TaskRun{{ID: "run_1", Agent: TaskRef{ID: "agt_1", Name: "Codex"}, Attempt: 1, State: "failed",
						Outputs: []TaskItem{}, StartedAt: sampleTask().CreatedAt, EndedAt: &ended}},
					Decisions: []TaskDecision{{RunID: "run_1", Verdict: "retry", Comment: "again", DecidedAt: ended}},
					Parent:    &TaskParent{ID: "tsk_0"},
					Children:  []TaskChild{{ID: "tsk_2", Title: "Ask", State: "done"}},
				},
				Messages: []TaskMessage{sampleTaskMessage()},
				HasMore:  true,
			},
		},
		{
			name: "take",
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.TakeTask(ctx, "tsk_1")
			},
			method: http.MethodPost, wantPath: "/api/agent/v1/tasks/tsk_1/take",
			status: http.StatusOK, resp: `{"task":` + sampleTaskJSON + `,"runId":"run_1","attempt":2}`,
			want: TakeResult{Task: sampleTask(), RunID: "run_1", Attempt: 2},
		},
		{
			name: "post a question with a reply and attachments",
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.PostMessage(ctx, "tsk_1", TaskPostReq{Kind: "question", Text: "which db?", ReplyTo: "tmg_0",
					Attachments: []string{"itm_2"}})
			},
			method: http.MethodPost, wantPath: "/api/agent/v1/tasks/tsk_1/messages",
			wantBody: `{"kind":"question","text":"which db?","replyTo":"tmg_0","attachments":["itm_2"]}`,
			status:   http.StatusCreated, resp: `{"message":` + sampleTaskMessageJSON + `,"state":"waiting"}`,
			want: PostResult{Message: sampleTaskMessage(), State: "waiting"},
		},
		{
			name: "complete with outputs",
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.CompleteTask(ctx, "tsk_1", []string{"itm_5", "itm_6"})
			},
			method: http.MethodPost, wantPath: "/api/agent/v1/tasks/tsk_1/complete",
			wantBody: `{"outputs":["itm_5","itm_6"]}`, status: http.StatusOK, resp: `{"state":"review"}`, want: "review",
		},
		{
			name: "complete without outputs sends an empty list",
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.CompleteTask(ctx, "tsk_1", nil)
			},
			method: http.MethodPost, wantPath: "/api/agent/v1/tasks/tsk_1/complete",
			wantBody: `{"outputs":[]}`, status: http.StatusOK, resp: `{"state":"done"}`, want: "done",
		},
		{
			name: "wait sends the wait in seconds",
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.WaitTasks(ctx, 45*time.Second)
			},
			method: http.MethodGet, wantPath: "/api/agent/v1/tasks/wait", wantQuery: "wait=45",
			status: http.StatusOK,
			resp: `{"tasks":[],"messages":[` + sampleTaskMessageJSON + `],"current":` +
				strings.Replace(sampleTaskJSON, `"state":"queued"`, `"state":"running"`, 1) + `}`,
			want: Delivery{Tasks: []Task{}, Messages: []TaskMessage{sampleTaskMessage()}, Current: &running},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestClient(t, staticTokens(), func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, tt.method, r.Method)
				assert.Equal(t, tt.wantPath, r.URL.EscapedPath())
				assert.Equal(t, tt.wantQuery, r.URL.RawQuery)
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				if tt.wantBody == "" {
					assert.Empty(t, body)
				} else {
					assert.JSONEq(t, tt.wantBody, string(body))
				}
				writeJSON(w, tt.status, tt.resp)
			})
			got, err := tt.call(t.Context(), c)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
