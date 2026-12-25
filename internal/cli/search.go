package cli

import (
	"strings"

	"github.com/jessevdk/go-flags"

	"github.com/desklet-io/desklet/internal/agentapi"
)

type SearchCommand struct {
	Desks []string   `long:"desk" description:"a desk id or name to search; repeat for more (default: every desk)"`
	Kind  string     `long:"kind" choice:"note" choice:"link" choice:"image" choice:"file" description:"only items of this kind"`
	Limit int        `long:"limit" description:"most items to return (server default 20, max 50)"`
	Args  SearchArgs `positional-args:"yes" required:"yes"`

	CommonHandler
}

type SearchArgs struct {
	Query []string `positional-arg-name:"query" required:"1" description:"the words to find in titles, text and links"`
}

func (cmd *SearchCommand) Execute([]string) error {
	query := strings.TrimSpace(strings.Join(cmd.Args.Query, " "))
	if query == "" {
		return &flags.Error{Type: flags.ErrRequired, Message: "a search query is required"}
	}
	api, err := cmd.api()
	if err != nil {
		return err
	}
	deskIDs := make([]string, 0, len(cmd.Desks))
	for _, ref := range cmd.Desks {
		id, err := resolveDesk(cmd.Ctx, api, ref)
		if err != nil {
			return err
		}
		deskIDs = append(deskIDs, id)
	}
	items, err := api.Search(cmd.Ctx, agentapi.SearchParams{Q: query, Desks: deskIDs, Kind: cmd.Kind, Limit: cmd.Limit})
	if err != nil {
		return err
	}
	if items == nil {
		items = []agentapi.Item{}
	}
	p := cmd.printer()
	if p.json {
		return p.printJSON(itemsView{Items: items})
	}
	if len(items) == 0 {
		p.info("No items found.")
		return nil
	}
	return p.table([]string{"ID", "KIND", "TITLE", "AUTHOR", "UPDATED"}, itemRows(items))
}
