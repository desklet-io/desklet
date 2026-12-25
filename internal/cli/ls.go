package cli

import (
	"strconv"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/agentapi"
)

const (
	maxTitleRunes = 60
	timeLayout    = "2006-01-02 15:04"
)

type LsCommand struct {
	Kind   string `long:"kind" choice:"note" choice:"link" choice:"image" choice:"file" description:"only items of this kind"`
	Since  string `long:"since" value-name:"TIME|DURATION" description:"only items updated after an RFC3339 time or a duration ago (2h)"`
	Done   string `long:"done" choice:"include" choice:"only" description:"include done items, or list only them"`
	Limit  int    `long:"limit" description:"items per page (server default 50, max 200)"`
	Cursor string `long:"cursor" description:"the cursor printed by the previous page"`
	Args   LsArgs `positional-args:"yes"`

	CommonHandler
	now func() time.Time
}

type LsArgs struct {
	Desk string `positional-arg-name:"desk" description:"desk id or name (default: the inbox)"`
}

func (cmd *LsCommand) Execute([]string) error {
	since, err := cmd.since()
	if err != nil {
		return err
	}
	api, err := cmd.api()
	if err != nil {
		return err
	}
	deskRef := cmd.Args.Desk
	var deskID string
	if deskRef == "" {
		inbox, err := inboxDesk(cmd.Ctx, api)
		if err != nil {
			return err
		}
		deskID = inbox.ID
	} else if deskID, err = resolveDesk(cmd.Ctx, api, deskRef); err != nil {
		return err
	}

	page, err := api.ListItems(cmd.Ctx, deskID, agentapi.ListParams{
		Since: since, Kind: cmd.Kind, Done: cmd.Done, Cursor: cmd.Cursor, Limit: cmd.Limit,
	})
	if err != nil {
		return err
	}
	if page.Items == nil {
		page.Items = []agentapi.Item{}
	}
	p := cmd.printer()
	if p.json {
		return p.printJSON(page)
	}
	if err := p.table([]string{"ID", "KIND", "TITLE", "AUTHOR", "UPDATED"}, itemRows(page.Items)); err != nil {
		return err
	}
	if page.NextCursor != nil {
		if deskRef == "" {
			deskRef = deskID
		}
		p.info("more: %s", cmd.nextPage(deskRef, since, *page.NextCursor))
	}
	return nil
}

func (cmd *LsCommand) nextPage(deskRef string, since *time.Time, cursor string) string {
	words := []string{"desklet", "ls", shellQuote(deskRef)}
	if cmd.Kind != "" {
		words = append(words, "--kind="+shellQuote(cmd.Kind))
	}
	if since != nil {
		words = append(words, "--since="+shellQuote(since.UTC().Format(time.RFC3339)))
	}
	if cmd.Done != "" {
		words = append(words, "--done="+shellQuote(cmd.Done))
	}
	if cmd.Limit != 0 {
		words = append(words, "--limit="+strconv.Itoa(cmd.Limit))
	}
	return strings.Join(append(words, "--cursor="+shellQuote(cursor)), " ")
}

func (cmd *LsCommand) since() (*time.Time, error) {
	if cmd.Since == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339, cmd.Since); err == nil {
		return &t, nil
	}
	d, err := time.ParseDuration(cmd.Since)
	if err != nil || d <= 0 {
		return nil, usageError("invalid --since %q: use an RFC3339 time or a duration such as 2h", cmd.Since)
	}
	now := time.Now
	if cmd.now != nil {
		now = cmd.now
	}
	t := now().Add(-d).UTC().Truncate(time.Second)
	return &t, nil
}

func itemRows(items []agentapi.Item) [][]string {
	rows := make([][]string, 0, len(items))
	for _, it := range items {
		rows = append(rows, []string{
			it.ID, it.Kind, truncateCell(clean(it.Title)), it.Author.Name,
			it.UpdatedAt.Local().Format(timeLayout),
		})
	}
	return rows
}

func truncateCell(s string) string {
	r := []rune(s)
	if len(r) <= maxTitleRunes {
		return s
	}
	return string(r[:maxTitleRunes-1]) + "…"
}

func shellQuote(s string) string {
	safe := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.'
	}
	if strings.IndexFunc(s, func(r rune) bool { return !safe(r) }) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(clean(s), "'", `'\''`) + "'"
}
