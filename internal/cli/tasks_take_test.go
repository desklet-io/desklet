package cli

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/agentapi"
	"github.com/desklet-io/desklet/internal/fakedesklet"
)

func TestTasksTakeCommand_Execute(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	first := srv.AddTask(fakedesklet.Task{Title: "First"})
	second := srv.AddTask(fakedesklet.Task{Title: "Second"})

	c := loggedIn(t, srv, fakedesklet.ModeRead)
	c.JSON = true
	require.NoError(t, runCmd(c, &TasksTakeCommand{Args: TaskArgs{Task: first.ID}}))
	var got agentapi.TakeResult
	require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got), stdout(c))
	assert.Equal(t, "running", got.Task.State)
	assert.Equal(t, 1, got.Attempt)

	c = loggedIn(t, srv, fakedesklet.ModeRead)
	require.NoError(t, runCmd(c, &TasksTakeCommand{Args: TaskArgs{Task: second.ID}}))
	assert.Equal(t, "Took "+second.ID+": Second (attempt 1)\n", stdout(c))

	err := runCmd(again(c), &TasksTakeCommand{Args: TaskArgs{Task: first.ID}})
	apiErr, ok := errors.AsType[*agentapi.APIError](err)
	require.True(t, ok, "a task taken by another agent is a conflict: %v", err)
	assert.Equal(t, 25, apiErr.Code)
	assert.Empty(t, describeError(err).Hint, "only a missing task points at the task list")

	err = runCmd(again(c), &TasksTakeCommand{Args: TaskArgs{Task: "tsk_404"}})
	assert.Equal(t, errorView{Message: "not found", Status: 404, Code: new(3), Hint: "check the id with `desklet tasks`"},
		describeError(err))
}
