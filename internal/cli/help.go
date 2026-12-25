package cli

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jessevdk/go-flags"
)

const helpColumns = 80

const rootHelp = "desklet reads your Desklet desks, adds files, notes and links to them, takes the tasks given to " +
	"agents, and runs your agents on this computer. `desklet help <command>` shows a command's flags and examples. " +
	"More: https://github.com/desklet-io/desklet#readme"

type HelpCommand struct {
	Args struct {
		Command []string `positional-arg-name:"command" description:"the command, for example: tasks take"`
	} `positional-args:"yes"`
}

type helpRequest struct {
	path []string
}

func (r *helpRequest) Error() string {
	return "help for " + strings.Join(r.path, " ")
}

func (cmd *HelpCommand) Execute([]string) error {
	return &helpRequest{path: cmd.Args.Command}
}

func checkHelpPath(p *flags.Parser, path []string) (errorView, bool) {
	cmd := p.Command
	for i, name := range path {
		sub := cmd.Find(name)
		if sub == nil || sub.Hidden {
			parent := strings.Join(append([]string{p.Name}, path[:i]...), " ")
			err := unknownCommandIn(parent, cmd, i == 0, name)
			return errorView{Message: err.Error(), Hint: "see `" + parent + " --help`"}, false
		}
		cmd = sub
	}
	return errorView{}, true
}

func writeHelp(w io.Writer, p *flags.Parser) {
	if help := p.FindOptionByLongName("help"); help != nil {
		help.Description = "show this help message"
	}
	if tasks := p.Find("tasks"); tasks.Active != nil {
		for _, o := range tasks.Options() {
			o.Hidden = true
		}
	}
	p.WriteHelp(w)
}

func describeCommands(cmds []*flags.Command) {
	for _, cmd := range cmds {
		if cmd.LongDescription == "" && cmd.ShortDescription != "" {
			r := []rune(cmd.ShortDescription)
			cmd.LongDescription = string(unicode.ToUpper(r[0])) + string(r[1:]) + "."
		}
		describeCommands(cmd.Commands())
	}
}

func activePath(p *flags.Parser) string {
	var path []string
	for cmd := p.Active; cmd != nil; cmd = cmd.Active {
		path = append(path, cmd.Name)
	}
	return strings.Join(path, " ")
}

var helpTails = map[string]string{"mcp": mcpClients}

type example struct {
	pipe string
	args []string
	note string
}

var examples = map[string][]example{
	"": {
		{args: []string{"login"}, note: "log in to read and add to your desks"},
		{args: []string{"ls"}, note: "the items in your inbox"},
		{args: []string{"put", "result.png", "--desk=Work"}},
		{args: []string{"help", "tasks", "take"}, note: "the help of one command"},
	},
	"setup": {
		{args: []string{"setup"}, note: "asks which program to use"},
		{args: []string{"setup", "claude-code"}},
		{args: []string{"setup", "claude-code", "--full-access"}, note: "also allow agents that change any of your files"},
	},
	"help":    {{args: []string{"help", "tasks", "take"}}},
	"version": {{args: []string{"version"}, note: "the details to include in a bug report"}},
	"login": {
		{args: []string{"login"}},
		{args: []string{"login", "--no-browser"}, note: "print the link instead of opening a browser"},
	},
	"logout": {{args: []string{"logout"}}},
	"desks":  {{args: []string{"desks"}}},
	"completion": {
		{args: []string{"completion", "zsh"}, note: "add `source <(desklet completion zsh)` to ~/.zshrc"},
		{args: []string{"completion", "bash"}},
	},
	"ls": {
		{args: []string{"ls"}, note: "the inbox"},
		{args: []string{"ls", "Work", "--kind=image", "--since=2h"}},
		{args: []string{"ls", "--done=only"}, note: "only items marked done"},
	},
	"get": {
		{args: []string{"get", "itm_123"}, note: "a note prints its text, a link its URL, a file is saved"},
		{args: []string{"get", "itm_123", "--output=report.pdf"}},
		{args: []string{"get", "itm_123", "--meta"}, note: "the item without its file"},
	},
	"put": {
		{args: []string{"put", "a.png", "b.png", "--desk=Work"}},
		{args: []string{"put", "https://example.com", "--title=Worth reading"}},
		{args: []string{"put", "answer.md", "--reply-to=itm_123"}, note: "a reply to an item"},
	},
	"note": {
		{args: []string{"note", "Call the bank on Monday"}},
		{args: []string{"note", "--title=Summary", "All done.", "--desk=Work"}},
		{pipe: "cat summary.md", args: []string{"note", "-"}, note: "the text from stdin"},
	},
	"search": {
		{args: []string{"search", "invoice"}},
		{args: []string{"search", "quarterly", "report", "--desk=Work", "--kind=file"}},
	},
	"tasks": {
		{args: []string{"tasks"}, note: "your open tasks"},
		{args: []string{"tasks", "--state=all"}},
		{args: []string{"tasks", "wait"}},
		{args: []string{"tasks", "take", "tsk_123"}},
		{args: []string{"tasks", "complete", "tsk_123", "--output=itm_456"}},
	},
	"tasks show": {{args: []string{"tasks", "show", "tsk_123"}}},
	"tasks take": {{args: []string{"tasks", "take", "tsk_123"}}},
	"tasks post": {
		{args: []string{"tasks", "post", "tsk_123", "--kind=question", "Dark or light logo?"}},
		{pipe: "cat answer.md", args: []string{"tasks", "post", "tsk_123", "--kind=answer", "-"}},
	},
	"tasks complete": {{args: []string{"tasks", "complete", "tsk_123", "--output=itm_456"}}},
	"tasks wait":     {{args: []string{"tasks", "wait"}, note: "wait up to 45 s for a task or a reply"}},
	"status": {
		{args: []string{"status", "working", "Resizing the screenshots", "--task=tsk_123"}},
		{args: []string{"status", "idle"}},
	},
	"receive": {
		{args: []string{"receive", "apple-banana-cherry-date"}},
		{args: []string{"receive", "apple", "banana", "cherry", "date", "--output=./shared/"}},
	},
	"host": {
		{args: []string{"host", "connect"}},
		{args: []string{"host", "doctor"}},
		{args: []string{"host", "folder", "add", "~/projects/my-app"}},
		{args: []string{"host", "login", "claude-code", "--key"}},
		{args: []string{"host", "install"}},
		{args: []string{"host", "status"}},
	},
	"host connect": {{args: []string{"host", "connect"}, note: "type the code it prints on the page, click Connect"}},
	"host allow-unprotected": {
		{args: []string{"host", "allow-unprotected"}},
		{args: []string{"host", "allow-unprotected", "--off"}},
	},
	"host allow-full-access": {
		{args: []string{"host", "allow-full-access"}},
		{args: []string{"host", "allow-full-access", "--off"}},
	},
	"host folder add": {
		{args: []string{"host", "folder", "add", "~/projects/landing"}},
		{args: []string{"host", "folder", "add", "~/projects/site", "--in-place"}, note: "agents change the folder itself"},
	},
	"host folder remove": {{args: []string{"host", "folder", "remove", "landing"}}},
	"host folder list":   {{args: []string{"host", "folder", "list"}}},
	"host folder rules": {
		{args: []string{"host", "folder", "rules", "~/notes"}, note: "print the rules"},
		{args: []string{"host", "folder", "rules", "~/notes", "rules.toml"}, note: "check and keep them"},
	},
	"host folder deliver": {
		{args: []string{"host", "folder", "deliver", "landing", "merge"}, note: "merge, never push"},
	},
	"host status":             {{args: []string{"host", "status"}}},
	"host protection":         {{args: []string{"host", "protection"}, note: "the protection state"}},
	"host protection on":      {{args: []string{"host", "protection", "on"}}},
	"host protection off":     {{args: []string{"host", "protection", "off"}}},
	"host protection network": {{args: []string{"host", "protection", "network", "registries"}}},
	"host protection read": {{args: []string{"host", "protection", "read", "add", "~/.local/share/mise/installs"},
		note: "the tools mise installs"}},
	"host protection read add":    {{args: []string{"host", "protection", "read", "add", "~/.local/share/mise/installs"}}},
	"host protection read remove": {{args: []string{"host", "protection", "read", "remove", "~/.local/share/mise/installs"}}},
	"host doctor":                 {{args: []string{"host", "doctor"}}},
	"host login": {
		{args: []string{"host", "login", "claude-code", "--key"}, note: "paste a key; Desklet never sees it"},
		{args: []string{"host", "login", "codex"}, note: "sign in with your ChatGPT plan"},
	},
	"host logs": {
		{args: []string{"host", "logs", "-f"}},
		{args: []string{"host", "logs", "--run=run_123"}},
	},
	"host run":            {{args: []string{"host", "run", "--max-runs=3"}}},
	"host install":        {{args: []string{"host", "install"}}},
	"host uninstall":      {{args: []string{"host", "uninstall"}}},
	"host reset-identity": {{args: []string{"host", "reset-identity"}}},
}

func writeExamples(w io.Writer, path string) error {
	list := examples[path]
	if len(list) == 0 {
		return nil
	}

	lines := make([]string, len(list))
	width := 0
	for i, ex := range list {
		lines[i] = "desklet " + shellJoin(ex.args)
		if ex.pipe != "" {
			lines[i] = ex.pipe + " | " + lines[i]
		}
		if ex.note != "" && noteFits(len(lines[i]), ex.note) {
			width = max(width, len(lines[i]))
		}
	}

	var b strings.Builder
	b.WriteString("Examples:\n")
	for i, ex := range list {
		switch {
		case ex.note == "":
			fmt.Fprintf(&b, "  %s\n", lines[i])
		case noteFits(width, ex.note):
			fmt.Fprintf(&b, "  %-*s  # %s\n", width, lines[i], ex.note)
		default:
			fmt.Fprintf(&b, "  # %s\n  %s\n", ex.note, lines[i])
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func noteFits(width int, note string) bool {
	return 2+width+4+utf8.RuneCountInString(note) <= helpColumns
}

var exampleSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./~-]+$`)

func shellJoin(args []string) string {
	words := make([]string, len(args))
	for i, arg := range args {
		words[i] = exampleWord(arg)
	}
	return strings.Join(words, " ")
}

func exampleWord(arg string) string {
	if flag, value, ok := strings.Cut(arg, "="); ok && strings.HasPrefix(flag, "--") && exampleSafe.MatchString(flag) {
		return flag + "=" + exampleWord(value)
	}
	if exampleSafe.MatchString(arg) {
		return arg
	}
	return shellQuote(arg)
}
