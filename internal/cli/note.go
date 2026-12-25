package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/jessevdk/go-flags"

	"github.com/desklet-io/desklet/internal/agentapi"
)

const (
	maxNoteBytes = 1 << 20
	stdinArg     = "-"
)

type NoteCommand struct {
	Title     string   `long:"title" description:"title of the note"`
	Desk      string   `long:"desk" description:"desk id or name (default: the inbox)"`
	VersionOf string   `long:"version-of" value-name:"ITEM" description:"add as a new version of this item (itm_…)"`
	Summary   string   `long:"summary" description:"with --version-of: what changed and why, in one line (at most 200 characters)"`
	ReplyTo   string   `long:"reply-to" value-name:"ITEM" description:"add as a reply to this item (itm_…)"`
	Args      NoteArgs `positional-args:"yes"`

	CommonHandler
}

type NoteArgs struct {
	Text []string `positional-arg-name:"text" description:"the note's text, or - to read it from stdin"`
}

func (cmd *NoteCommand) Execute([]string) error {
	if err := checkSummary(cmd.Summary, cmd.VersionOf); err != nil {
		return err
	}
	body, err := cmd.body()
	if err != nil {
		return err
	}
	if strings.TrimSpace(cmd.Title) == "" && strings.TrimSpace(body) == "" {
		return &flags.Error{Type: flags.ErrRequired, Message: "a note needs text or --title"}
	}
	api, err := cmd.api()
	if err != nil {
		return err
	}
	var deskID string
	if cmd.Desk != "" {
		if deskID, err = resolveDesk(cmd.Ctx, api, cmd.Desk); err != nil {
			return err
		}
	}
	it, err := api.CreateItem(cmd.Ctx, agentapi.CreateItemReq{
		DeskID: deskID, Kind: agentapi.KindNote, Title: cmd.Title, Body: body, VersionOf: cmd.VersionOf, Summary: cmd.Summary,
		InReplyTo: cmd.ReplyTo,
	})
	if err != nil {
		return err
	}
	return printAdded(cmd.printer(), it, []agentapi.Item{it})
}

func (cmd *NoteCommand) body() (string, error) {
	return cmd.readText(cmd.Args.Text, maxNoteBytes, "the note")
}

func (c Common) readText(args []string, limit int, what string) (string, error) {
	text := strings.Join(args, " ")
	if len(args) == 1 && args[0] == stdinArg {
		if c.terminal(c.Stdin) {
			_, _ = fmt.Fprintf(c.Stderr, "Reading %s from stdin; end it with Ctrl-D (Ctrl-Z, Enter on Windows)\n", what)
		}

		data, err := io.ReadAll(io.LimitReader(c.Stdin, int64(limit)+1))
		if err != nil {
			return "", fmt.Errorf("read stdin: %w", err)
		}
		text = string(data)
	}
	if len(text) > limit {
		return "", fmt.Errorf("%s is longer than %d KiB", what, limit>>10)
	}
	return text, nil
}
