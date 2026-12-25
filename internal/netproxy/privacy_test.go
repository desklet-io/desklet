package netproxy

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrivacy_registries(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../PRIVACY.md")
	require.NoError(t, err)

	_, section, ok := strings.Cut(string(data), "\n## Where they connect\n")
	require.True(t, ok, "PRIVACY.md has no destinations section")
	section, _, _ = strings.Cut(section, "\n## ")

	var row string
	for line := range strings.Lines(section) {
		if strings.Contains(line, "`registries` network rule") {
			row, _, _ = strings.Cut(strings.TrimPrefix(line, "|"), "|")
		}
	}
	require.NotEmpty(t, row, "PRIVACY.md has no row for the registries rule")

	for _, d := range registryDomains {
		assert.Contains(t, row, "`"+d+"`", "the registries row of PRIVACY.md misses %s", d)
	}
}
