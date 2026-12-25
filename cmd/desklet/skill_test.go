package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jessevdk/go-flags"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/cli"
)

const skillPath = "../../skills/desklet/SKILL.md"

func TestSkill_frontmatter(t *testing.T) {
	data, err := os.ReadFile(skillPath)
	require.NoError(t, err)

	meta, body, err := splitFrontmatter(string(data))
	require.NoError(t, err)

	assert.Regexp(t, `^[a-z0-9-]{1,64}$`, meta["name"])
	assert.Equal(t, filepath.Base(filepath.Dir(skillPath)), meta["name"])
	assert.NotEmpty(t, meta["description"])
	assert.LessOrEqual(t, len(meta["description"]), 1024)
	assert.LessOrEqual(t, strings.Count(body, "\n"), 130)
}

func TestSkill_commandsParse(t *testing.T) {
	data, err := os.ReadFile(skillPath)
	require.NoError(t, err)

	lines := commandLines(string(data))
	require.GreaterOrEqual(t, len(lines), 20)

	for _, line := range lines {
		assert.NoError(t, parseCommand(line), line)
	}
}

func TestSkill_listsEveryCommand(t *testing.T) {
	data, err := os.ReadFile(skillPath)
	require.NoError(t, err)

	var opts cli.Options
	var common cli.Common
	proseOnly := map[string]bool{"login": true, "logout": true, "mcp": true, "host": true, "setup": true, "help": true,
		"version": true, "completion": true}
	for _, cmd := range cli.NewParser(&opts, &common).Commands() {
		if proseOnly[cmd.Name] || cmd.Hidden {
			continue
		}
		assert.True(t, strings.Contains(string(data), "| `desklet "+cmd.Name), "the Commands table has no %q row", cmd.Name)
	}
}

func TestSkill_hostInProseOnly(t *testing.T) {
	data, err := os.ReadFile(skillPath)
	require.NoError(t, err)

	assert.Contains(t, string(data), "Never run `desklet setup` or `desklet host` commands")
	for _, line := range commandLines(string(data)) {
		assert.NotRegexp(t, `^desklet (host|setup)\b`, envPrefix.ReplaceAllString(line, ""))
	}
}

func TestSkill_parseCommand(t *testing.T) {
	tests := []struct {
		name    string
		line    string
		wantErr bool
	}{
		{name: "flags and positionals", line: `desklet put a.png --desk=Work --reply-to=itm_1`},
		{name: "quoted text", line: `desklet tasks post tsk_1 --kind=question "Which size?"`},
		{name: "env prefix", line: `DESKLET_JSON=1 desklet desks`},
		{name: "global flag only", line: `desklet --version`},
		{name: "cut at a pipe", line: `desklet get itm_1 -o - | wc -c`},
		{name: "cut at a redirect", line: `desklet get itm_1 -o - > out.png`},
		{name: "cut at a separator", line: `desklet desks; desklet --bogus`},
		{name: "cut at a comment", line: `desklet desks # lists --bogus`},
		{name: "hash inside a word", line: `desklet receive https://desklet.io/r#t=x`},
		{name: "unknown flag", line: `desklet put a.png --bogus`, wantErr: true},
		{name: "unknown command", line: `desklet remove itm_1`, wantErr: true},
		{name: "bad choice", line: `desklet ls --kind=video`, wantErr: true},
		{name: "missing required argument", line: `desklet get`, wantErr: true},
		{name: "unterminated quote", line: `desklet note "text`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := parseCommand(tt.line)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestSkill_commandLines(t *testing.T) {
	md := "desklet desks\n```bash\ndesklet desks\n  DESKLET_JSON=1 desklet ls\ncurl x | sh\n```\n`desklet get`\n" +
		"| Command | What |\n|---|---|\n" +
		"| `desklet get itm_1 [-o PATH]` / `--meta` | a `desklet ls` |\n" +
		"| `desklet status idle\\|working [--state=open\\|all]` | x |\n"
	assert.Equal(t, []string{
		"desklet desks", "DESKLET_JSON=1 desklet ls", "desklet get itm_1 -o PATH", "desklet status idle --state=open",
	}, commandLines(md))
}

func splitFrontmatter(doc string) (meta map[string]string, body string, err error) {
	rest, ok := strings.CutPrefix(doc, "---\n")
	if !ok {
		return nil, "", errors.New("no frontmatter")
	}
	front, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		return nil, "", errors.New("unterminated frontmatter")
	}

	meta = map[string]string{}
	for line := range strings.SplitSeq(front, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return nil, "", fmt.Errorf("bad frontmatter line %q", line)
		}
		meta[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}
	return meta, body, nil
}

var (
	envPrefix    = regexp.MustCompile(`^([A-Z_][A-Z0-9_]*=\S*\s+)+`)
	codeSpan     = regexp.MustCompile("`([^`]+)`")
	alternatives = regexp.MustCompile(`\\\|[^\s\\\]]+`)
)

func commandLines(md string) []string {
	var lines []string
	inCode := false
	for line := range strings.SplitSeq(md, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") {
			inCode = !inCode
			continue
		}
		if inCode && strings.HasPrefix(envPrefix.ReplaceAllString(line, ""), "desklet ") {
			lines = append(lines, line)
		}
		if !inCode && strings.HasPrefix(line, "| `desklet ") {
			lines = append(lines, tableCommands(line)...)
		}
	}
	return lines
}

// tableCommands reads the first cell of a Commands row: [x] marks an optional part, a\|b a choice.
func tableCommands(row string) []string {
	cell, _, _ := strings.Cut(strings.TrimPrefix(row, "|"), " | ")
	var lines []string
	for _, m := range codeSpan.FindAllStringSubmatch(cell, -1) {
		if !strings.HasPrefix(m[1], "desklet ") {
			continue
		}
		line := alternatives.ReplaceAllString(m[1], "")
		lines = append(lines, strings.NewReplacer("[", "", "]", "").Replace(line))
	}
	return lines
}

func parseCommand(line string) error {
	words, err := shellWords(envPrefix.ReplaceAllString(line, ""))
	if err != nil {
		return err
	}
	if len(words) == 0 || words[0] != "desklet" {
		return fmt.Errorf("not a desklet command: %q", line)
	}

	var opts cli.Options
	var common cli.Common
	p := cli.NewParser(&opts, &common)
	p.CommandHandler = func(cmd flags.Commander, args []string) error {
		if cmd == nil && len(args) > 0 {
			return fmt.Errorf("unknown command %q", args[0])
		}
		return nil
	}
	_, err = p.ParseArgs(words[1:])
	return err
}

func shellWords(s string) ([]string, error) {
	var words []string
	var cur strings.Builder
	inWord := false
	var quote rune
	for _, r := range s {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			cur.WriteRune(r)
		case r == '"' || r == '\'':
			quote, inWord = r, true
		case r == '#' && !inWord:
			return words, nil
		case strings.ContainsRune("|>&;", r):
			if inWord {
				words = append(words, cur.String())
			}
			return words, nil
		case r == ' ' || r == '\t':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, errors.New("unterminated quote")
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words, nil
}
