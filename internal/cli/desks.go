package cli

import (
	"fmt"
	"strconv"

	"github.com/desklet-io/desklet/internal/agentapi"
)

type DesksCommand struct {
	CommonHandler
}

func (cmd *DesksCommand) Execute([]string) error {
	api, err := cmd.api()
	if err != nil {
		return err
	}
	list, err := api.Desks(cmd.Ctx)
	if err != nil {
		return err
	}
	p := cmd.printer()
	if p.json {
		if list.Desks == nil {
			list.Desks = []agentapi.Desk{}
		}
		return p.printJSON(list)
	}
	rows := make([][]string, 0, len(list.Desks))
	for _, d := range list.Desks {
		name, open := d.Name, ""
		if d.Inbox {
			name += " (inbox)"
		}
		if d.OpenCount != nil {
			open = strconv.Itoa(*d.OpenCount)
		}
		rows = append(rows, []string{d.ID, name, open})
	}
	if err := p.table([]string{"ID", "NAME", "OPEN"}, rows); err != nil {
		return err
	}
	_, err = fmt.Fprintf(p.out, "mode: %s\n", clean(list.Mode))
	return err
}
