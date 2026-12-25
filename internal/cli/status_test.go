package cli

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/agentapi"
	"github.com/desklet-io/desklet/internal/fakedesklet"
)

func TestStatusCommand_Execute(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	shot := srv.AddItem(fakedesklet.Item{Kind: "image", Title: "shot.png"})
	task := srv.AddTask(fakedesklet.Task{Title: "Resize", Inputs: []string{shot.ID}})

	setStatusAs := func(t *testing.T, c Common, cmd StatusCommand) agentapi.Status {
		t.Helper()
		c.JSON = true
		require.NoError(t, runCmd(c, &cmd))
		var got struct {
			Status agentapi.Status `json:"status"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout(c)), &got), stdout(c))
		assert.Empty(t, stderr(c))
		return got.Status
	}
	setStatus := func(t *testing.T, mode string, cmd StatusCommand) agentapi.Status {
		t.Helper()
		return setStatusAs(t, loggedIn(t, srv, mode), cmd)
	}

	t.Run("working on the own task", func(t *testing.T) {
		c := loggedIn(t, srv, fakedesklet.ModeRead)
		require.NoError(t, runCmd(c, &TasksTakeCommand{Args: TaskArgs{Task: task.ID}}))
		st := setStatusAs(t, again(c), StatusCommand{Task: task.ID,
			Args: StatusArgs{State: "working", Text: []string{"Resizing", "the", "screenshot"}}})
		assert.Equal(t, "working", st.State)
		assert.Equal(t, "Resizing the screenshot", st.Text)
		assert.Equal(t, new(task.ID), st.TaskID)
		assert.Equal(t, new(shot.ID), st.ItemID)
	})

	t.Run("idle", func(t *testing.T) {
		st := setStatus(t, fakedesklet.ModeAppend, StatusCommand{Item: shot.ID, Args: StatusArgs{State: "idle"}})
		assert.Equal(t, "idle", st.State)
		assert.Nil(t, st.ItemID)
		assert.Nil(t, st.TaskID)
	})

	t.Run("read mode can set a status", func(t *testing.T) {
		st := setStatus(t, fakedesklet.ModeRead, StatusCommand{
			Item: shot.ID, Args: StatusArgs{State: "working", Text: []string{"Reading"}},
		})
		assert.Equal(t, new(shot.ID), st.ItemID)
	})

	t.Run("human", func(t *testing.T) {
		c := loggedIn(t, srv, fakedesklet.ModeRead)
		require.NoError(t, runCmd(c, &StatusCommand{Args: StatusArgs{State: "working", Text: []string{"Reading", "docs"}}}))
		assert.Equal(t, "Status: working: Reading docs\n", stdout(c))
		assert.Empty(t, stderr(c))

		c = loggedIn(t, srv, fakedesklet.ModeRead)
		require.NoError(t, runCmd(c, &StatusCommand{Args: StatusArgs{State: "idle"}}))
		assert.Equal(t, "Status: idle\n", stdout(c))
	})
}

func TestRun_statusErrors(t *testing.T) {
	t.Parallel()
	srv := fakedesklet.New(t, fakedesklet.Opts{})
	before := len(srv.Requests())
	code, out, errOut := runArgs(t, srv, fakedesklet.ModeAppend, "status", "busy")
	assert.Equal(t, 2, code)
	assert.Empty(t, out)
	assert.JSONEq(t, `{"schemaVersion":1,"error":{"message":"invalid state \"busy\": use idle, working or done",`+
		`"hint":"see `+"`desklet status --help`"+`"}}`, errOut)
	assert.Len(t, srv.Requests(), before)
}
