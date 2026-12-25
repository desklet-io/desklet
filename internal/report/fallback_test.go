package report

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFallback(t *testing.T) {
	facts := Facts{
		Title:       "Fix the cart",
		Instruction: "The total is wrong.",
		Files: []File{
			{Path: "src/store/cart.ts", Status: "modified", Added: 12, Removed: 3},
			{Path: "docs/new.md", Status: "added", Added: 40},
		},
		Attention: "careful",
		Signals:   []Signal{{Kind: "tests_missing", Level: "careful", Detail: "Changes code with no test changed or run"}},
	}

	tests := []struct {
		name    string
		last    string
		stop    string
		outcome string
		summary string
	}{
		{"end of turn", "I fixed the total.", "end_turn", "done", "Summary unavailable. I fixed the total."},
		{"max tokens", "I was fixing", "max_tokens", "partial", "Summary unavailable. I was fixing"},
		{"max turn requests", "", "max_turn_requests", "partial", "Summary unavailable."},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := Fallback(facts, tt.last, tt.stop)

			assert.Equal(t, tt.outcome, r.Outcome)
			assert.Equal(t, tt.summary, r.Summary)
			assert.Equal(t, "Fix the cart\n\nThe total is wrong.", r.Asked)
			assert.Equal(t, "2 files changed, +52 −3.", r.Changes.Overview)
			assert.Equal(t, facts.Files, r.Changes.Files)
			assert.Equal(t, Attention{Level: "careful", Signals: facts.Signals}, r.Attention)
			requireValid(t, r)
		})
	}

	long := Fallback(facts, strings.Repeat("x", 5000), "end_turn")
	assert.Len(t, []rune(long.Summary), 4000)
	assert.True(t, strings.HasPrefix(long.Summary, "Summary unavailable. x"))
}
