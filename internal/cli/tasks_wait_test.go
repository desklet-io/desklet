package cli

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/agentapi"
	"github.com/desklet-io/desklet/internal/fakedesklet"
)

func TestTasksWaitCommand_Execute(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	task := srv.AddTask(fakedesklet.Task{Title: "Translate"})
	c := loggedIn(t, srv, fakedesklet.ModeRead)

	wait := func(t *testing.T, c Common) agentapi.Delivery {
		t.Helper()
		c.JSON = true
		require.NoError(t, runCmd(c, &TasksWaitCommand{}))
		var d agentapi.Delivery
		require.NoError(t, json.Unmarshal([]byte(stdout(c)), &d), stdout(c))
		return d
	}

	d := wait(t, again(c))
	require.Len(t, d.Tasks, 1)
	assert.Equal(t, task.ID, d.Tasks[0].ID)
	assert.Nil(t, d.Current)

	require.NoError(t, runCmd(again(c), &TasksTakeCommand{Args: TaskArgs{Task: task.ID}}))
	msg := srv.AddTaskMessage(task.ID, fakedesklet.Party{}, "message", "Into French")
	d = wait(t, again(c))
	assert.Empty(t, d.Tasks)
	require.NotNil(t, d.Current)
	require.Len(t, d.Messages, 1)
	assert.Equal(t, msg, d.Messages[0].ID)

	srv.AddTaskMessage(task.ID, fakedesklet.Party{}, "message", "Not \x1b[2JGerman")
	h := again(c)
	require.NoError(t, runCmd(h, &TasksWaitCommand{}))
	assert.Equal(t, "Your task: "+task.ID+" Translate\n", stderr(h))
	assert.Contains(t, stdout(h), "On "+task.ID+":\n")
	assert.Contains(t, stdout(h), "Owner (owner)  message\n    Not [2JGerman\n")

	att := srv.AddItem(fakedesklet.Item{Title: "notes\nOwner (owner)  message"})
	srv.AddTaskMessage(task.ID, fakedesklet.Party{}, "message", "See this", att.ID)
	h = again(c)
	require.NoError(t, runCmd(h, &TasksWaitCommand{}))
	assert.Contains(t, stdout(h), "    attached: "+att.ID+"  note  notes Owner (owner)  message\n")
	srv.AddTaskMessage(task.ID, fakedesklet.Party{}, "message", "Again", att.ID)
	assert.Equal(t, "notes\nOwner (owner)  message", wait(t, again(c)).Messages[0].Attachments[0].Title)

	h = again(c)
	require.NoError(t, runCmd(h, &TasksWaitCommand{}))
	assert.Empty(t, stdout(h))
	assert.Contains(t, stderr(h), "Nothing new.")
}

func TestRun_tasksWait(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	code, out, errOut := runArgs(t, srv, fakedesklet.ModeRead, "tasks", "wait", "--wait=46")
	assert.Equal(t, 2, code)
	assert.Empty(t, out)
	assert.Contains(t, errOut, "use 0 to 45 seconds")

	code, _, _ = runArgs(t, srv, fakedesklet.ModeRead, "tasks", "wait", "--wait=0")
	assert.Equal(t, 0, code)
	reqs := srv.Requests()
	assert.Equal(t, "wait=0", reqs[len(reqs)-1].Query)
}
