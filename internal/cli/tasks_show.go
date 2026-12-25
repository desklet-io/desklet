package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/desklet-io/desklet/internal/agentapi"
)

type TasksShowCommand struct {
	Before string   `long:"before" value-name:"MESSAGE" description:"page back: the messages before this one (tmg_…)"`
	Args   TaskArgs `positional-args:"yes"`

	CommonHandler
}

type TaskArgs struct {
	Task string `positional-arg-name:"task" required:"yes" description:"task id (tsk_…)"`
}

func (cmd *TasksShowCommand) Execute([]string) error {
	api, err := cmd.api()
	if err != nil {
		return err
	}
	th, err := api.Task(cmd.Ctx, cmd.Args.Task, cmd.Before)
	if err != nil {
		return taskLookup(err)
	}
	p := cmd.printer()
	if p.json {
		return p.printJSON(th)
	}
	writeTask(p.out, th)
	if th.HasMore && len(th.Messages) > 0 {
		p.info("Older messages: desklet tasks show %s --before=%s", shellQuote(th.Task.ID), shellQuote(th.Messages[0].ID))
	}
	return nil
}

func writeTask(w io.Writer, th agentapi.TaskThread) {
	t := th.Task
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s  %s\n", oneLine(t.ID), oneLine(t.State), oneLine(t.Title))
	fmt.Fprintf(&b, "Desk: %s\n", oneLine(t.Desk.Name))
	if t.Queue != nil {
		fmt.Fprintf(&b, "Queue: %s (%s)\n", oneLine(t.Queue.Name), oneLine(t.Queue.ID))
	}
	fmt.Fprintf(&b, "From: %s, %s\n", oneLine(partyName(t.From)), t.CreatedAt.Local().Format(timeLayout))

	if t.Instruction != "" {
		fmt.Fprintf(&b, "\nInstruction:\n%s\n", indent(t.Instruction, "    "))
	}
	if t.Queue != nil && t.Queue.Instruction != "" {
		fmt.Fprintf(&b, "\nQueue instruction:\n%s\n", indent(t.Queue.Instruction, "    "))
	}

	if len(t.Inputs) > 0 {
		b.WriteString("\nInputs:\n")
		for _, in := range t.Inputs {
			line := fmt.Sprintf("  %s  %s  %s", oneLine(in.ID), oneLine(in.Kind), oneLine(in.Title))
			if in.Changed {
				line += "  (changed since the task was made)"
			}
			b.WriteString(line + "\n")
		}
	}
	if t.Queue != nil && len(t.Queue.References) > 0 {
		b.WriteString("\nReferences:\n")
		for _, r := range t.Queue.References {
			fmt.Fprintf(&b, "  %s  %s  %s\n", oneLine(r.ID), oneLine(r.Kind), oneLine(r.Title))
		}
	}

	if len(t.Runs) > 0 {
		b.WriteString("\nRuns:\n")
		for _, r := range t.Runs {
			fmt.Fprintf(&b, "  %s  attempt %d  %s  %s  %s\n", oneLine(r.ID), r.Attempt, oneLine(r.State), oneLine(r.Agent.Name),
				r.StartedAt.Local().Format(timeLayout))
		}
	}

	if len(th.Messages) > 0 {
		b.WriteString("\nMessages:\n")
		for _, m := range th.Messages {
			writeMessage(&b, m)
		}
	}
	_, _ = io.WriteString(w, clean(b.String()))
}

func writeMessage(b *strings.Builder, m agentapi.TaskMessage) {
	fmt.Fprintf(b, "  %s  %s  %s  %s", oneLine(m.ID), m.CreatedAt.Local().Format(timeLayout), oneLine(partyName(m.From)),
		oneLine(m.Kind))
	if m.ReplyTo != nil {
		fmt.Fprintf(b, "  reply to %s", oneLine(*m.ReplyTo))
	}
	b.WriteString("\n")
	for _, line := range strings.Split(m.Text, "\n") {
		b.WriteString("    " + line + "\n")
	}
	for _, a := range m.Attachments {
		fmt.Fprintf(b, "    attached: %s  %s  %s\n", oneLine(a.ID), oneLine(a.Kind), oneLine(a.Title))
	}
}

func indent(s, prefix string) string {
	return prefix + strings.ReplaceAll(s, "\n", "\n"+prefix)
}

var lineBreaks = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ")

func oneLine(s string) string {
	return lineBreaks.Replace(s)
}
