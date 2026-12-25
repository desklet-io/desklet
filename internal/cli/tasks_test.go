package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/agentapi"
	"github.com/desklet-io/desklet/internal/fakedesklet"
)

func again(c Common) Common {
	c.Stdout, c.Stderr = &bytes.Buffer{}, &bytes.Buffer{}
	return c
}

func TestTasksCommand_Execute(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	review := &fakedesklet.TaskRef{ID: "que_1", Name: "Review"}
	queued := srv.AddTask(fakedesklet.Task{Title: "Check \x1b[2Jthe spec", Queue: review})
	guest := srv.AddTask(fakedesklet.Task{Title: "Translate", From: fakedesklet.Party{Type: "human", Role: "guest", Name: "Ann"}})
	done := srv.AddTask(fakedesklet.Task{Title: "Old", State: "done", Queue: review})

	tests := []struct {
		name  string
		cmd   TasksCommand
		human bool
		want  []string
	}{
		{name: "open by default", human: true, want: []string{guest.ID, queued.ID}},
		{name: "all", cmd: TasksCommand{State: "all"}, want: []string{done.ID, guest.ID, queued.ID}},
		{name: "queue", cmd: TasksCommand{Queue: "que_1"}, want: []string{queued.ID}},
		{name: "limit", cmd: TasksCommand{Limit: 1}, want: []string{guest.ID}},
		{name: "empty", cmd: TasksCommand{State: "closed", Queue: "que_9"}, human: true, want: []string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name+"/json", func(t *testing.T) {
			c := loggedIn(t, srv, fakedesklet.ModeRead)
			c.JSON = true
			cmd := tc.cmd
			require.NoError(t, runCmd(c, &cmd))
			var got struct {
				Tasks []agentapi.Task `json:"tasks"`
			}
			require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got), stdout(c))
			require.NotNil(t, got.Tasks)
			ids := make([]string, 0, len(got.Tasks))
			for _, task := range got.Tasks {
				ids = append(ids, task.ID)
			}
			assert.Equal(t, tc.want, ids)
		})
		if !tc.human {
			continue
		}
		t.Run(tc.name+"/human", func(t *testing.T) {
			c := loggedIn(t, srv, fakedesklet.ModeRead)
			cmd := tc.cmd
			require.NoError(t, runCmd(c, &cmd))
			if len(tc.want) == 0 {
				assert.Empty(t, stdout(c))
				assert.Equal(t, "No tasks.\n", stderr(c))
				return
			}
			lines := strings.Split(strings.TrimSuffix(stdout(c), "\n"), "\n")
			require.Len(t, lines, len(tc.want)+1)
			assert.Regexp(t, `^ID\s+STATE\s+QUEUE\s+FROM\s+TITLE$`, lines[0])
			for i, id := range tc.want {
				assert.True(t, strings.HasPrefix(lines[i+1], id+" "), lines[i+1])
			}
		})
	}

	t.Run("human rows", func(t *testing.T) {
		c := loggedIn(t, srv, fakedesklet.ModeRead)
		require.NoError(t, runCmd(c, &TasksCommand{}))
		assert.NotContains(t, stdout(c), "\x1b")
		assert.Regexp(t, guest.ID+`\s+queued\s+-\s+Ann \(guest\)\s+Translate\n`, stdout(c))
		assert.Regexp(t, queued.ID+`\s+queued\s+Review\s+Owner \(owner\)\s+Check \[2Jthe spec\n`, stdout(c))
	})
}

func TestRun_tasks(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	task := srv.AddTask(fakedesklet.Task{Title: "Translate"})

	code, out, _ := runArgs(t, srv, fakedesklet.ModeRead, "tasks")
	assert.Equal(t, 0, code)
	assert.Contains(t, out, task.ID)
	reqs := srv.Requests()
	assert.Equal(t, "state=open", reqs[len(reqs)-1].Query)

	for _, args := range [][]string{{"tasks", "take", task.ID, "--state=all"}, {"tasks", "wait", "--limit=5"}} {
		code, out, errOut := runArgs(t, srv, fakedesklet.ModeAppend, args...)
		assert.Equal(t, 2, code, args)
		assert.Empty(t, out)
		assert.Contains(t, errOut, "--state, --queue and --limit apply only to")
	}

	code, _, errOut := runArgs(t, srv, fakedesklet.ModeAppend, "tasks", "take", task.ID)
	assert.Equal(t, 0, code, errOut)
}
