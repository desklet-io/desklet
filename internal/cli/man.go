package cli

import (
	"strings"

	"github.com/jessevdk/go-flags"
)

type ManCommand struct {
	CommonHandler
}

func (cmd *ManCommand) Execute([]string) error {
	p := NewParser(&Options{}, &Common{})
	p.ShortDescription = "the shared desk for you and your agents"
	p.LongDescription = manQuotes(p.LongDescription)
	manQuoteCommands(p.Commands())
	p.WriteManPage(cmd.Stdout)
	return nil
}

func manQuoteCommands(cmds []*flags.Command) {
	for _, c := range cmds {
		c.LongDescription = manQuotes(c.LongDescription)
		manQuoteCommands(c.Commands())
	}
}

// go-flags makes `text' bold, so each closing backtick of a `code` span becomes an apostrophe
func manQuotes(s string) string {
	var b strings.Builder
	open := false
	for _, r := range s {
		if r == '`' {
			if open {
				r = '\''
			}
			open = !open
		}
		b.WriteRune(r)
	}
	return b.String()
}
