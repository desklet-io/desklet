package report

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	remarkA = "rmk_AAAAAAAAAAAA"
	remarkB = "rmk_BBBBBBBBBBBB"
)

func TestMerge(t *testing.T) {
	a, err := Extract(`{"asked": "the agent's words", "outcome": "done", "summary": "Fixed.",
		"worth_knowing": ["The old total stays on paid orders."],
		"changes": {"files": [
			{"path": "src/store/cart.ts", "status": "deleted", "added": 999, "removed": 999, "flags": [], "note": "n"},
			{"path": "docs/new.md", "purpose": "explains the cart"},
			{"path": "src/unknown.ts", "purpose": "not changed"}]},
		"remarks": [{"id": "` + remarkA + `", "status": "addressed"}, {"id": "` + remarkB + `", "status": "addressed"}],
		"attention": {"signals": [{"kind": "outside_task", "detail": "d"}]}}`)
	require.NoError(t, err)

	a, _ = Clean(a)
	facts := Facts{
		Title:       "Fix the cart",
		Instruction: "The total is wrong.",
		Files: []File{
			{Path: "docs/new.md", Status: "added", Added: 40},
			{Path: "src/store/cart.ts", Status: "modified", Added: 12, Removed: 3, Flags: []string{"critical_path"}},
		},
		Attention: "deep",
		Signals:   []Signal{{Kind: "critical_path", Level: "deep", Detail: "Changes a critical path: src/store/cart.ts"}},
		Remarks:   []string{remarkA},
	}

	r := Merge(a, facts)

	assert.Equal(t, []File{
		{Path: "docs/new.md", Status: "added", Added: 40, Purpose: "explains the cart"},
		{Path: "src/store/cart.ts", Status: "modified", Added: 12, Removed: 3, Flags: []string{"critical_path"}, Note: "n"},
	}, r.Changes.Files)
	assert.Equal(t, []Remark{{ID: remarkA, Status: "addressed"}}, r.Remarks)
	assert.Equal(t, "Fix the cart\n\nThe total is wrong.", r.Asked, "the host fills asked from the task")
	assert.Equal(t, []string{"The old total stays on paid orders."}, r.WorthKnowing)
	assert.Equal(t, Attention{Level: "deep", Signals: facts.Signals}, r.Attention)
	requireValid(t, r)
}

func TestFit(t *testing.T) {
	files := make([]File, 0, 3000)
	agent := make([]AgentFile, 0, 3000)
	for i := range 3000 {
		f := File{Path: fmt.Sprintf("src/pkg%04d/file.go", i), Status: "modified", Added: i % 50, Removed: 1}
		if i%100 == 0 {
			f.Flags = []string{"critical_path"}
		}
		files = append(files, f)
		agent = append(agent, AgentFile{Path: f.Path, Purpose: strings.Repeat("p", 100), Note: strings.Repeat("n", 100)})
	}

	how := make31(strings.Repeat("h", 900))[:30]
	r := Merge(Agent{Outcome: "done", Summary: "s", How: how, Files: agent},
		Facts{Title: "t", Files: files, Attention: "deep"})
	fit := Fit(r, MaxBytes, MaxFiles)

	require.LessOrEqual(t, len(fit.Changes.Files), MaxFiles)
	flagged := 0
	for _, f := range fit.Changes.Files {
		assert.Empty(t, f.Note)
		if len(f.Flags) > 0 {
			flagged++
		} else {
			assert.Empty(t, f.Purpose)
		}
	}
	assert.Equal(t, 30, flagged, "every flagged file survives the cap")
	assert.Len(t, fit.How, 30, "how is cut only after the files")
	assert.Len(t, r.Changes.Files, 3000, "the merged report is left alone")
	assert.NotEmpty(t, r.Changes.Files[0].Note)
	requireValid(t, fit)

	small := Fit(r, 20<<10, MaxFiles)
	for _, f := range small.Changes.Files {
		assert.NotEmpty(t, f.Flags)
	}
	assert.Len(t, small.How, 10)
	data, err := json.Marshal(small)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(data), 20<<10)

	for i := range files {
		files[i].Path = fmt.Sprintf("src/%s/%04d.go", strings.Repeat("d", 200), i)
		files[i].Flags = []string{"critical_path", "runs_code"}
	}
	signals := make([]Signal, 16)
	for i := range signals {
		signals[i] = Signal{Kind: "critical_path", Level: "careful", Paths: slices.Repeat([]string{strings.Repeat("p", 1024)}, 20)}
	}
	wide := Fallback(Facts{Title: "t", Files: files, Attention: "deep", Signals: signals}, "", "end_turn")
	fit = Fit(wide, MaxBytes, MaxFiles)
	requireValid(t, fit)
	assert.NotEmpty(t, fit.Changes.Files, "flagged files are cut, not all dropped")
	assert.Less(t, len(fit.Changes.Files), MaxFiles)
	require.Len(t, fit.Attention.Signals, 16, "signals keep their kinds")
	assert.Empty(t, fit.Attention.Signals[0].Paths, "signal paths go when they alone pass the limit")
	assert.Len(t, wide.Attention.Signals[0].Paths, 20, "the input report is left alone")

	ids := make([]string, maxRemarks)
	remarks := make([]Remark, maxRemarks)
	for i := range remarks {
		ids[i] = fmt.Sprintf("rmk_%012d", i)
		remarks[i] = Remark{ID: ids[i], Status: RemarkAddressed, Note: strings.Repeat("語", maxNote)}
	}
	long := Merge(Agent{Outcome: "done", Summary: "kept", Remarks: remarks},
		Facts{Title: "t", Remarks: ids, Attention: "deep"})
	fit = Fit(long, MaxBytes, MaxFiles)
	data, err = json.Marshal(fit)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(data), MaxBytes, "agent text alone can pass the limit")
	assert.Equal(t, "kept", fit.Summary)
	require.Len(t, fit.Remarks, maxRemarks, "remark statuses survive")
	assert.Empty(t, fit.Remarks[0].Note)
	assert.NotEmpty(t, long.Remarks[0].Note, "the input report is left alone")
}
