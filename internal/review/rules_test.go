package review

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	data := `
version = 1

[critical]
paths = ["app/payments/**", "db/migrations/**"]

[flows.checkout]
paths = ["app/payments/**", "src/store/cart.ts"]
critical = true

[flows.pay-v2]
paths = ["app/pay/**"]

[thresholds]
large_change_lines = 250
`
	rules, err := Parse([]byte(data))
	require.NoError(t, err)

	require.Len(t, rules.Critical, 2)
	assert.True(t, rules.Critical[1].Match("db/migrations/0001.sql"))
	assert.Equal(t, 250, rules.LargeChangeLines)

	require.Len(t, rules.Flows, 2)
	assert.Equal(t, "checkout", rules.Flows[0].Name)
	assert.True(t, rules.Flows[0].Critical)
	assert.True(t, rules.Flows[0].Paths[1].Match("src/store/cart.ts"))
	assert.Equal(t, "pay-v2", rules.Flows[1].Name)
	assert.False(t, rules.Flows[1].Critical)
}

func TestParse_empty(t *testing.T) {
	rules, err := Parse(nil)
	require.NoError(t, err)
	assert.Equal(t, Default(), rules)
	assert.Equal(t, 400, rules.LargeChangeLines)
}

func TestParse_refused(t *testing.T) {
	many := `[critical]
paths = [` + strings.Repeat(`"a/**",`, MaxPatterns+1) + `]`

	tests := []struct {
		name, data, err string
	}{
		{"unknown top key", "criticals = 1", `unknown key "criticals"`},
		{"unknown flow key", "[flows.x]\npath = [\"a/**\"]", `unknown key "flows.x.path"`},
		{"bad version", "version = 2", "version 2"},
		{"bad flow name", "[flows.Checkout]\npaths = [\"a/**\"]", `flow name "Checkout"`},
		{"too many patterns", many, "patterns, at most 200"},
		{"bad pattern", "[critical]\npaths = [\"../secret\"]", "not allowed"},
		{"leading slash", "[critical]\npaths = [\"/etc/**\"]", "leading /"},
		{"threshold out of range", "[thresholds]\nlarge_change_lines = 0", "large_change_lines"},
		{"syntax error has a line", "[critical]\npaths = [", "line"},
		{"too large", "# " + strings.Repeat("x", MaxRulesSize), "larger than 64 KiB"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.data))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.err)
		})
	}
}
