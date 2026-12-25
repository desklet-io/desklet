package review

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var backticked = regexp.MustCompile("`([^`]+)`")

func TestProtocol_builtinPatterns(t *testing.T) {
	data, err := os.ReadFile("../../docs/protocol.md")
	require.NoError(t, err)

	_, section, ok := strings.Cut(string(data), "\n### Built-in patterns\n")
	require.True(t, ok, "docs/protocol.md has no built-in patterns section")
	section, _, _ = strings.Cut(section, "\n### ")

	type row struct{ flag, patterns, except []string }
	documented := map[string]row{}
	for line := range strings.Lines(section) {
		cells := strings.Split(strings.TrimSpace(line), "|")
		if len(cells) != 6 || cells[1] == " Family " || strings.HasPrefix(cells[1], "---") {
			continue
		}

		name := strings.TrimSpace(cells[1])
		require.NotContains(t, documented, name, "family %q is listed twice", name)
		documented[name] = row{flag: ticked(cells[2]), patterns: ticked(cells[3]), except: ticked(cells[4])}
	}

	require.Len(t, documented, len(families), "docs/protocol.md lists other families than builtin.go")
	for _, f := range families {
		doc, ok := documented[f.name]
		require.True(t, ok, "family %q is missing from docs/protocol.md", f.name)

		var flag []string
		if f.flag != "" {
			flag = []string{f.flag}
		}
		assert.ElementsMatch(t, flag, doc.flag, "family %q: flag", f.name)
		assert.ElementsMatch(t, f.patterns, doc.patterns, "family %q: patterns", f.name)
		assert.ElementsMatch(t, f.except, doc.except, "family %q: exceptions", f.name)
	}
}

func ticked(cell string) []string {
	matches := backticked.FindAllStringSubmatch(cell, -1)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, m[1])
	}

	return out
}
