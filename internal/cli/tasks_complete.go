package cli

import (
	"fmt"
)

type TasksCompleteCommand struct {
	Output []string `long:"output" value-name:"ITEM" description:"an item you put as the result (itm_…; repeat for more)"`
	Args   TaskArgs `positional-args:"yes"`

	CommonHandler
}

func (cmd *TasksCompleteCommand) Execute([]string) error {
	api, err := cmd.api()
	if err != nil {
		return err
	}
	state, err := api.CompleteTask(cmd.Ctx, cmd.Args.Task, cmd.Output)
	if err != nil {
		return taskLookup(err)
	}
	p := cmd.printer()
	if p.json {
		return p.printJSON(struct {
			State string `json:"state"`
		}{state})
	}
	_, err = fmt.Fprintln(p.out, clean(fmt.Sprintf("Completed %s; the task is %s", cmd.Args.Task, state)))
	return err
}
