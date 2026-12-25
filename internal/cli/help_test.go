package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jessevdk/go-flags"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func runHelp(t *testing.T, jsonMode bool, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	c := &Common{Ctx: t.Context(), Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut, Version: "v9.9.9", JSON: jsonMode}
	code = run(c, args)
	return code, out.String(), errOut.String()
}

func TestHelpCommand_Execute(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		args, same   []string
		json         bool
		wantExamples string
	}{
		{name: "root", args: []string{"help"}, same: []string{"--help"}, wantExamples: "desklet help tasks take"},
		{name: "command", args: []string{"help", "ls"}, same: []string{"ls", "--help"}, wantExamples: "desklet ls --done=only"},
		{name: "subcommand", args: []string{"help", "tasks", "take"}, same: []string{"tasks", "take", "--help"},
			wantExamples: "desklet tasks take tsk_123"},
		{name: "piped output stays text", args: []string{"help", "ls"}, same: []string{"ls", "--help"}, json: true,
			wantExamples: "desklet ls --done=only"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errOut := runHelp(t, tc.json, tc.args...)
			assert.Equal(t, 0, code)
			assert.Empty(t, errOut)
			assert.True(t, strings.HasPrefix(out, "Usage:\n"), out)
			assert.Contains(t, out, "\nExamples:\n")
			assert.Contains(t, out, "\n  "+tc.wantExamples)

			_, sameOut, _ := runHelp(t, tc.json, tc.same...)
			assert.Equal(t, sameOut, out)
		})
	}

	t.Run("unknown command", func(t *testing.T) {
		code, out, errOut := runHelp(t, false, "help", "tasks", "tak")
		assert.Equal(t, 2, code)
		assert.Empty(t, out)
		assert.Equal(t, "error: unknown command \"tak\" for `desklet tasks`, did you mean \"take\"?\n"+
			"hint: see `desklet tasks --help`\n", errOut)
	})
}

func TestRun_noCommand(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, usage, msg string
		args             []string
	}{
		{name: "root", args: nil, usage: "desklet [OPTIONS] [command]", msg: "a command is required: completion, desks, " +
			"get, help, host, login, logout, ls, mcp, note, put, receive, search, setup, status, tasks or version"},
		{name: "group", args: []string{"host", "folder"}, usage: "desklet [OPTIONS] host [host-OPTIONS] folder <command>",
			msg: "a command is required: add, deliver, list, remove or rules"},
	}
	for _, tc := range tests {
		t.Run(tc.name+"/human", func(t *testing.T) {
			code, out, errOut := runHelp(t, false, tc.args...)
			assert.Equal(t, 2, code)
			assert.Empty(t, out)
			assert.Contains(t, errOut, "Usage:\n  "+tc.usage+"\n")
		})

		t.Run(tc.name+"/json", func(t *testing.T) {
			code, out, errOut := runHelp(t, true, tc.args...)
			assert.Equal(t, 2, code)
			assert.Empty(t, out)

			var got struct {
				Error errorView `json:"error"`
			}
			require.NoError(t, json.Unmarshal([]byte(errOut), &got))
			assert.Equal(t, tc.msg, got.Error.Message)
		})
	}
}

func TestExamples_parse(t *testing.T) {
	t.Parallel()
	var opts Options
	p := NewParser(&opts, &Common{})
	p.CommandHandler = func(_ flags.Commander, args []string) error {
		if len(args) > 0 {
			return usageError("unexpected argument %q", args[0])
		}
		return nil
	}

	paths := map[string]*flags.Command{"": p.Command}
	var walk func(prefix string, cmds []*flags.Command)
	walk = func(prefix string, cmds []*flags.Command) {
		for _, cmd := range cmds {
			if cmd.Hidden {
				continue
			}
			path := strings.TrimSpace(prefix + " " + cmd.Name)
			paths[path] = cmd
			walk(path, cmd.Commands())
		}
	}
	walk("", p.Commands())

	for path, list := range examples {
		_, ok := paths[path]
		assert.True(t, ok, "%q is not a command path", path)
		for _, ex := range list {
			_, err := p.ParseArgs(ex.args)
			assert.NoError(t, err, "%q: %v", path, ex.args)
		}
	}

	for path, cmd := range paths {
		if path == "mcp" || len(cmd.Commands()) > 0 {
			continue
		}
		assert.NotEmpty(t, examples[path], "%q has no examples", path)
	}
}
