package cli

import (
	"errors"
	"net/http"

	"github.com/desklet-io/desklet/internal/agentapi"
)

type TasksCommand struct {
	State string `long:"state" choice:"open" choice:"closed" choice:"all" default:"open" description:"which tasks to list"`
	Queue string `long:"queue" value-name:"QUEUE" description:"only the tasks of this queue (que_…)"`
	Limit int    `long:"limit" description:"most tasks to return (server default 50, max 200)"`

	Show     TasksShowCommand     `command:"show" description:"print a task with its instructions, items, runs and messages"`
	Take     TasksTakeCommand     `command:"take" description:"take a queued task and start working on it"`
	Post     TasksPostCommand     `command:"post" description:"post a message, a question or an answer on your task"`
	Complete TasksCompleteCommand `command:"complete" description:"finish your task with the items you put"`
	Wait     TasksWaitCommand     `command:"wait" description:"wait for tasks offered to you and messages on your task"`

	CommonHandler
}

func (cmd *TasksCommand) Execute([]string) error {
	api, err := cmd.api()
	if err != nil {
		return err
	}
	tasks, err := api.Tasks(cmd.Ctx, agentapi.TaskListParams{State: cmd.State, Queue: cmd.Queue, Limit: cmd.Limit})
	if err != nil {
		return err
	}
	if tasks == nil {
		tasks = []agentapi.Task{}
	}
	p := cmd.printer()
	if p.json {
		return p.printJSON(struct {
			Tasks []agentapi.Task `json:"tasks"`
		}{tasks})
	}
	if len(tasks) == 0 {
		p.info("No tasks.")
		return nil
	}
	return printTasks(p, tasks)
}

func taskLookup(err error) error {
	ae, ok := errors.AsType[*agentapi.APIError](err)
	if ok && ae.Status == http.StatusNotFound && ae.Code == agentapi.CodeNotFound {
		return &hintError{err: err, hint: "check the id with `desklet tasks`"}
	}
	return err
}

func printTasks(p printer, tasks []agentapi.Task) error {
	rows := make([][]string, 0, len(tasks))
	for _, t := range tasks {
		rows = append(rows, []string{t.ID, t.State, queueName(t.Queue), truncateCell(partyName(t.From)), truncateCell(t.Title)})
	}
	return p.table([]string{"ID", "STATE", "QUEUE", "FROM", "TITLE"}, rows)
}

func queueName(q *agentapi.TaskRef) string {
	if q == nil {
		return "-"
	}
	return q.Name
}

func partyName(p agentapi.Party) string {
	name := p.Name
	if name == "" {
		name = p.Type
	}
	if p.Role == "" {
		return name
	}
	return name + " (" + p.Role + ")"
}
