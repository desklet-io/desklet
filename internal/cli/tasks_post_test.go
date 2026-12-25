package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/agentapi"
	"github.com/desklet-io/desklet/internal/fakedesklet"
)

func TestTasksPostCommand_Execute(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	draft := srv.AddItem(fakedesklet.Item{Title: "draft"})
	task := srv.AddTask(fakedesklet.Task{Title: "Write"})
	c := loggedIn(t, srv, fakedesklet.ModeRead)
	require.NoError(t, runCmd(c, &TasksTakeCommand{Args: TaskArgs{Task: task.ID}}))

	t.Run("json message from stdin", func(t *testing.T) {
		c := again(c)
		c.JSON = true
		c.Stdin = strings.NewReader("line 1\nline 2\n")
		require.NoError(t, runCmd(c, &TasksPostCommand{Kind: "message", Attach: []string{draft.ID},
			Args: TasksPostArgs{Task: task.ID, Text: []string{"-"}}}))
		var got agentapi.PostResult
		require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got), stdout(c))
		assert.Equal(t, "line 1\nline 2", got.Message.Text)
		assert.Equal(t, "running", got.State)
		require.Len(t, got.Message.Attachments, 1)
		assert.Equal(t, draft.ID, got.Message.Attachments[0].ID)
		assert.Empty(t, stderr(c))
	})

	t.Run("message typed in a terminal", func(t *testing.T) {
		c := again(c)
		c.Stdin = strings.NewReader("typed\n")
		c.seams.terminal = func() bool { return true }
		require.NoError(t, runCmd(c, &TasksPostCommand{Kind: "message", Args: TasksPostArgs{Task: task.ID, Text: []string{"-"}}}))
		assert.Equal(t, "Reading the message from stdin; end it with Ctrl-D (Ctrl-Z, Enter on Windows)\n", stderr(c))
	})

	t.Run("human question waits", func(t *testing.T) {
		c := again(c)
		require.NoError(t, runCmd(c, &TasksPostCommand{Kind: "question",
			Args: TasksPostArgs{Task: task.ID, Text: []string{"Which", "size?"}}}))
		assert.Regexp(t, `^Posted tmg_\d+; the task is waiting\n$`, stdout(c))
	})
}

func TestRun_tasksPostErrors(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	task := srv.AddTask(fakedesklet.Task{Title: "Write"})
	before := len(srv.Requests())
	code, out, errOut := runArgs(t, srv, fakedesklet.ModeRead, "tasks", "post", task.ID, "--kind=message")
	assert.Equal(t, 2, code)
	assert.Empty(t, out)
	assert.Contains(t, errOut, "a message needs text")
	assert.Len(t, srv.Requests(), before)
}
