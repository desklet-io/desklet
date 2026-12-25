package cli

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/fakedesklet"
)

func TestTasksCompleteCommand_Execute(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	result := srv.AddItem(fakedesklet.Item{Title: "result"})
	reviewed := srv.AddTask(fakedesklet.Task{Title: "Reviewed", Review: true})
	direct := srv.AddTask(fakedesklet.Task{Title: "Direct"})

	c := loggedIn(t, srv, fakedesklet.ModeAppend)
	require.NoError(t, runCmd(c, &TasksTakeCommand{Args: TaskArgs{Task: reviewed.ID}}))
	c = again(c)
	c.JSON = true
	require.NoError(t, runCmd(c, &TasksCompleteCommand{Output: []string{result.ID}, Args: TaskArgs{Task: reviewed.ID}}))
	assert.JSONEq(t, `{"schemaVersion":1,"state":"review"}`, stdout(c))
	got, _ := srv.Task(reviewed.ID)
	assert.Equal(t, []string{result.ID}, got.Outputs)

	c = loggedIn(t, srv, fakedesklet.ModeRead)
	require.NoError(t, runCmd(c, &TasksTakeCommand{Args: TaskArgs{Task: direct.ID}}))
	c = again(c)
	require.NoError(t, runCmd(c, &TasksCompleteCommand{Args: TaskArgs{Task: direct.ID}}))
	assert.Equal(t, "Completed "+direct.ID+"; the task is done\n", stdout(c))
}
