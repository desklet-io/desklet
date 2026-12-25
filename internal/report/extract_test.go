package report

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtract(t *testing.T) {
	const obj = `{"schema": 1, "asked": "Fix the cart", "outcome": "done", "summary": "Fixed it.", "extra": true}`

	tests := []struct {
		name    string
		reply   string
		summary string
		err     string
	}{
		{"bare", obj, "Fixed it.", ""},
		{"fenced", "Here it is:\n```json\n" + obj + "\n```\n", "Fixed it.", ""},
		{"wrapped in text", "Sure. " + obj + " Hope that helps {not json}", "Fixed it.", ""},
		{"braces inside strings", `{"asked": "a } b", "outcome": "done", "summary": "uses \"{\" and }"}`,
			`uses "{" and }`, ""},
		{"the last fenced block wins",
			"```json\n{\"asked\": \"a\", \"outcome\": \"done\", \"summary\": \"first\"}\n```\nthen\n```JSON\n" +
				"{\"asked\": \"a\", \"outcome\": \"done\", \"summary\": \"second\"}\n```", "second", ""},
		{"no object", "I could not write a report.", "", "no JSON object found"},
		{"bad JSON", `{"asked": "a", "outcome": done}`, "", "invalid JSON"},
		{"unclosed object", `{"asked": "a"`, "", "invalid JSON"},
		{"a missing summary", `{"asked": "a", "outcome": "done"}`, "", `"summary" is missing`},
		{"a blank summary and a bad outcome", `{"asked": "a", "outcome": "finished", "summary": " \u0000 "}`, "",
			`"summary" is missing; "outcome" must be "done", "partial" or "blocked"`},
		{"a summary of the wrong type", `{"asked": "a", "outcome": "done", "summary": ["x"]}`, "", `"summary" is missing`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, err := Extract(tt.reply)
			if tt.err != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.summary, a.Summary)
		})
	}
}

func TestExtract_lenient(t *testing.T) {
	a, err := Extract(`{"outcome": "partial", "summary": "s",
		"worth_knowing": ["w1", 7, "w2"],
		"how": "not a list",
		"changes": {"overview": "o", "files": [{"path": "x.go", "purpose": "p"}, 7], "flows": [{"name": "checkout"}]},
		"checks": [{"name": "go test", "result": "passed"}, {"name": 5}],
		"diagram": {"nodes": [{"id": "a", "label": "A"}], "edges": "none"},
		"pull_request": "https://example.com/pr/1",
		"attention": {"level": "quick", "signals": [{"kind": "outside_task", "detail": "d", "paths": ["y.go"]}]}}`)
	require.NoError(t, err)

	assert.Equal(t, []string{"w1", "w2"}, a.WorthKnowing)
	assert.Nil(t, a.How)
	assert.Equal(t, "o", a.Overview)
	assert.Equal(t, []AgentFile{{Path: "x.go", Purpose: "p"}}, a.Files)
	assert.Equal(t, []Flow{{Name: "checkout"}}, a.Flows)
	assert.Equal(t, []Check{{Name: "go test", Result: "passed"}}, a.Checks)
	assert.Equal(t, &Diagram{Nodes: []Node{{ID: "a", Label: "A"}}}, a.Diagram)
	assert.Nil(t, a.PullRequest)
	assert.Equal(t, []Signal{{Kind: "outside_task", Detail: "d", Paths: []string{"y.go"}}}, a.Signals)
}
