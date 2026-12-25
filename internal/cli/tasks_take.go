package cli

import (
	"fmt"
)

type TasksTakeCommand struct {
	Args TaskArgs `positional-args:"yes"`

	CommonHandler
}

func (cmd *TasksTakeCommand) Execute([]string) error {
	api, err := cmd.api()
	if err != nil {
		return err
	}
	res, err := api.TakeTask(cmd.Ctx, cmd.Args.Task)
	if err != nil {
		return taskLookup(err)
	}
	p := cmd.printer()
	if p.json {
		return p.printJSON(res)
	}
	_, err = fmt.Fprintln(p.out, clean(fmt.Sprintf("Took %s: %s (attempt %d)", res.Task.ID, res.Task.Title, res.Attempt)))
	return err
}
