package report

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestClean(t *testing.T) {
	nodes := func(n int) []Node {
		out := make([]Node, n)
		for i := range out {
			out[i] = Node{ID: fmt.Sprintf("n%d", i), Label: "Node"}
		}
		return out
	}

	tests := []struct {
		name    string
		in      Agent
		check   func(t *testing.T, a Agent)
		dropped []string
	}{
		{"strings are cut, NULs removed and blank lines dropped",
			Agent{Summary: " \x00" + strings.Repeat("s", 5000), How: []string{"one", " ", strings.Repeat("h", 1200)}},
			func(t *testing.T, a Agent) {
				assert.Len(t, []rune(a.Summary), 4000)
				assert.True(t, strings.HasPrefix(a.Summary, "sss"))
				assert.Len(t, a.How, 2)
				assert.Len(t, []rune(a.How[1]), 1000)
			}, nil},
		{"a worth knowing entry is cut to 500 characters",
			Agent{WorthKnowing: []string{strings.Repeat("w", 600)}},
			func(t *testing.T, a Agent) {
				assert.Len(t, []rune(a.WorthKnowing[0]), 500)
			}, nil},
		{"bidi and C1 controls are removed, tabs, newlines and paths kept",
			Agent{Summary: "paid\u202e\u009b in full", How: []string{"step\tone\nnext"},
				Files: []AgentFile{{Path: "a\u202eb.go"}}},
			func(t *testing.T, a Agent) {
				assert.Equal(t, "paid in full", a.Summary)
				assert.Equal(t, []string{"step\tone\nnext"}, a.How)
				assert.Equal(t, "a\u202eb.go", a.Files[0].Path)
			}, nil},
		{"lists are cut to their limits",
			Agent{How: make31("h"), Questions: make31("q"), WorthKnowing: append(make31("w")[:3], strings.Repeat("w", 600))},
			func(t *testing.T, a Agent) {
				assert.Equal(t, []string{"w0", "w1", "w2"}, a.WorthKnowing, "a 4th worth knowing entry is dropped")
				assert.Len(t, a.How, 30)
				assert.Len(t, a.Questions, 20)
			}, nil},
		{"an edge to an unknown node and a self loop",
			Agent{Diagram: &Diagram{Nodes: nodes(2), Edges: [][]string{{"n0", "n1"}, {"n0", "zz"}, {"n1", "n1"}}}},
			func(t *testing.T, a Agent) {
				assert.Equal(t, [][]string{{"n0", "n1"}}, a.Diagram.Edges)
			},
			[]string{`diagram: edge "n0→zz" names an unknown node`, `diagram: edge "n1→n1" joins a node to itself`}},
		{"a 41st node and its edges",
			Agent{Diagram: &Diagram{Nodes: nodes(41), Edges: [][]string{{"n0", "n39"}, {"n0", "n40"}}}},
			func(t *testing.T, a Agent) {
				assert.Len(t, a.Diagram.Nodes, 40)
				assert.Equal(t, [][]string{{"n0", "n39"}}, a.Diagram.Edges)
			},
			[]string{`diagram: node "n40" is past 40 nodes`, `diagram: edge "n0→n40" names an unknown node`}},
		{"a 65-character label is cut",
			Agent{Diagram: &Diagram{Nodes: []Node{{ID: "a", Label: strings.Repeat("l", 65)}}}},
			func(t *testing.T, a Agent) {
				assert.Len(t, []rune(a.Diagram.Nodes[0].Label), 64)
			}, nil},
		{"a bad node id drops the diagram",
			Agent{Diagram: &Diagram{Nodes: []Node{{ID: "a", Label: "A"}, {ID: "b c", Label: "B"}}}},
			func(t *testing.T, a Agent) {
				assert.Nil(t, a.Diagram)
			},
			[]string{`diagram: node id "b c" is invalid or repeated`}},
		{"an http:// pull request",
			Agent{PullRequest: &PullRequest{Title: "t", URL: "http://example.com/pr/1"}},
			func(t *testing.T, a Agent) {
				assert.Nil(t, a.PullRequest)
			},
			[]string{`pull_request: url "http://example.com/pr/1" is not an https:// URL`}},
		{"a bad check result",
			Agent{Checks: []Check{{Name: "go test", Result: "passed"}, {Name: "lint", Result: "ok"}}},
			func(t *testing.T, a Agent) {
				assert.Equal(t, []Check{{Name: "go test", Result: "passed"}}, a.Checks)
			},
			[]string{`checks: "lint" has result "ok"`}},
		{"a bad remark status and a repeated id",
			Agent{Remarks: []Remark{{ID: "rmk_A", Status: "addressed"}, {ID: "rmk_A", Status: "addressed"},
				{ID: "rmk_B", Status: "done"}}},
			func(t *testing.T, a Agent) {
				assert.Equal(t, []Remark{{ID: "rmk_A", Status: "addressed"}}, a.Remarks)
			},
			[]string{`remarks: id "rmk_A" is invalid or repeated`, `remarks: rmk_B has status "done"`}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, dropped := Clean(tt.in)
			tt.check(t, a)
			assert.Equal(t, tt.dropped, dropped)
		})
	}
}

func make31(prefix string) []string {
	out := make([]string, 31)
	for i := range out {
		out[i] = fmt.Sprintf("%s%d", prefix, i)
	}
	return out
}
