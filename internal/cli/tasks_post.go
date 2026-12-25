package cli

import (
	"fmt"
	"strings"

	"github.com/jessevdk/go-flags"

	"github.com/desklet-io/desklet/internal/agentapi"
)

const maxMessageBytes = 32 << 10

type TasksPostCommand struct {
	Kind    string        `long:"kind" choice:"message" choice:"question" choice:"answer" required:"yes" description:"a message, a question that waits for the reply, or an answer that finishes the task"`
	ReplyTo string        `long:"reply-to" value-name:"MESSAGE" description:"the message this one replies to (tmg_…)"`
	Attach  []string      `long:"attach" value-name:"ITEM" description:"an item to attach (itm_…; repeat for more; not with an answer)"`
	Args    TasksPostArgs `positional-args:"yes"`

	CommonHandler
}

type TasksPostArgs struct {
	Task string   `positional-arg-name:"task" required:"yes" description:"task id (tsk_…)"`
	Text []string `positional-arg-name:"text" description:"the text, or - to read it from stdin"`
}

func (cmd *TasksPostCommand) Execute([]string) error {
	text, err := cmd.readText(cmd.Args.Text, maxMessageBytes, "the message")
	if err != nil {
		return err
	}
	if strings.TrimSpace(text) == "" {
		return &flags.Error{Type: flags.ErrRequired, Message: "a message needs text"}
	}
	api, err := cmd.api()
	if err != nil {
		return err
	}
	res, err := api.PostMessage(cmd.Ctx, cmd.Args.Task, agentapi.TaskPostReq{
		Kind: cmd.Kind, Text: text, ReplyTo: cmd.ReplyTo, Attachments: cmd.Attach,
	})
	if err != nil {
		return taskLookup(err)
	}
	p := cmd.printer()
	if p.json {
		return p.printJSON(res)
	}
	_, err = fmt.Fprintln(p.out, clean(fmt.Sprintf("Posted %s; the task is %s", res.Message.ID, res.State)))
	return err
}
