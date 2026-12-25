package cli

import (
	"fmt"
	"slices"
	"strings"

	"github.com/desklet-io/desklet/internal/agentapi"
)

var statusStates = []string{"idle", "working", "done"}

type StatusCommand struct {
	Item string     `long:"item" value-name:"ITEM" description:"the item being worked on (itm_…)"`
	Task string     `long:"task" value-name:"TASK" description:"the task being worked on (tsk_…)"`
	Args StatusArgs `positional-args:"yes"`

	CommonHandler
}

type StatusArgs struct {
	State string   `positional-arg-name:"idle|working|done" required:"yes" description:"the agent's state"`
	Text  []string `positional-arg-name:"text" description:"a short line on what it is doing (at most 200 characters)"`
}

func (cmd *StatusCommand) Execute([]string) error {
	if !slices.Contains(statusStates, cmd.Args.State) {
		return usageError("invalid state %q: use idle, working or done", cmd.Args.State)
	}
	api, err := cmd.api()
	if err != nil {
		return err
	}
	st, err := api.SetStatus(cmd.Ctx, agentapi.StatusReq{
		State: cmd.Args.State, Text: strings.Join(cmd.Args.Text, " "), ItemID: cmd.Item, TaskID: cmd.Task,
	})
	if err != nil {
		return err
	}
	p := cmd.printer()
	if p.json {
		return p.printJSON(struct {
			Status agentapi.Status `json:"status"`
		}{st})
	}
	line := "Status: " + clean(st.State)
	if st.Text != "" {
		line += ": " + clean(st.Text)
	}
	_, err = fmt.Fprintln(p.out, line)
	return err
}
