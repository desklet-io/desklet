package cli

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/agentapi"
)

const maxTaskWait = 45

type TasksWaitCommand struct {
	Wait int `long:"wait" value-name:"SECONDS" default:"45" description:"how long to wait for something new, 0 to 45 seconds"`

	CommonHandler
}

func (cmd *TasksWaitCommand) Execute([]string) error {
	if cmd.Wait < 0 || cmd.Wait > maxTaskWait {
		return usageError("invalid --wait \"%d\": use 0 to %d seconds", cmd.Wait, maxTaskWait)
	}
	api, err := cmd.api()
	if err != nil {
		return err
	}
	d, err := api.WaitTasks(cmd.Ctx, time.Duration(cmd.Wait)*time.Second)
	if err != nil {
		return err
	}
	if d.Tasks == nil {
		d.Tasks = []agentapi.Task{}
	}
	if d.Messages == nil {
		d.Messages = []agentapi.TaskMessage{}
	}
	p := cmd.printer()
	if p.json {
		return p.printJSON(d)
	}

	if d.Current != nil {
		p.info("Your task: %s %s", d.Current.ID, d.Current.Title)
	}
	if len(d.Tasks) == 0 && len(d.Messages) == 0 {
		p.info("Nothing new.")
		return nil
	}
	if len(d.Tasks) > 0 {
		if err := printTasks(p, d.Tasks); err != nil {
			return err
		}
	}
	var b strings.Builder
	for _, m := range d.Messages {
		fmt.Fprintf(&b, "On %s:\n", m.TaskID)
		writeMessage(&b, m)
	}
	_, err = io.WriteString(p.out, clean(b.String()))
	return err
}
