package report

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

var (
	serverRemarkID = regexp.MustCompile(`^rmk_[1-9A-HJ-NP-Za-km-z]{12}$`)
	serverNodeID   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)
)

func requireValid(t *testing.T, r Report) {
	t.Helper()

	data, err := json.Marshal(r)
	require.NoError(t, err)
	require.LessOrEqual(t, len(data), 256<<10)

	var got Report
	require.NoError(t, json.Unmarshal(data, &got))
	require.NoError(t, validate(got))
}

func validate(r Report) error {
	errs := []error{
		when(r.Schema != 1, "schema must be 1"),
		length("asked", r.Asked, 1, 4000),
		when(!slices.Contains([]string{"done", "partial", "blocked"}, r.Outcome), "outcome %q", r.Outcome),
		length("summary", r.Summary, 1, 4000),
		texts("worth_knowing", r.WorthKnowing, 3, 500),
		texts("how", r.How, 30, 1000),
		length("changes.overview", r.Changes.Overview, 0, 4000),
		when(len(r.Changes.Files) > 2000, "changes.files: %d", len(r.Changes.Files)),
		when(len(r.Changes.Flows) > 30, "changes.flows: %d", len(r.Changes.Flows)),
		when(len(r.Checks) > 30, "checks: %d", len(r.Checks)),
		when(len(r.Remarks) > 50, "remarks: %d", len(r.Remarks)),
		texts("questions", r.Questions, 20, 1000),
	}

	for _, f := range r.Changes.Files {
		errs = append(errs,
			when(f.Path == "" || len(f.Path) > 1024, "file path %q", f.Path),
			when(!slices.Contains([]string{"added", "modified", "deleted", "renamed"}, f.Status), "file status %q", f.Status),
			when(f.Added < 0 || f.Removed < 0, "file lines of %s", f.Path),
			when(len(f.Flags) > 16, "file flags of %s", f.Path),
			length("purpose", f.Purpose, 0, 1000), length("note", f.Note, 0, 1000))
	}

	for _, f := range r.Changes.Flows {
		errs = append(errs, length("flow name", f.Name, 1, 64), length("flow what", f.What, 0, 1000))
	}

	if d := r.Diagram; d != nil {
		errs = append(errs, when(len(d.Nodes) > 40, "nodes: %d", len(d.Nodes)),
			when(len(d.Edges) > 80, "edges: %d", len(d.Edges)))
		ids := map[string]bool{}
		for _, n := range d.Nodes {
			errs = append(errs, when(!serverNodeID.MatchString(n.ID) || ids[n.ID], "node id %q", n.ID),
				length("label", n.Label, 1, 64))
			ids[n.ID] = true
		}
		for _, e := range d.Edges {
			errs = append(errs, when(len(e) != 2 || !ids[e[0]] || !ids[e[1]] || e[0] == e[1], "edge %v", e))
		}
	}

	for _, c := range r.Checks {
		errs = append(errs, length("check name", c.Name, 1, 200), length("command", c.Command, 0, 500),
			when(!slices.Contains([]string{"passed", "failed", "not run"}, c.Result), "check result %q", c.Result))
	}

	seen := map[string]bool{}
	for _, m := range r.Remarks {
		errs = append(errs, when(!serverRemarkID.MatchString(m.ID) || seen[m.ID], "remark id %q", m.ID),
			when(!slices.Contains([]string{"addressed", "not addressed"}, m.Status), "remark status %q", m.Status),
			length("remark note", m.Note, 0, 2000))
		seen[m.ID] = true
	}

	if p := r.PullRequest; p != nil {
		errs = append(errs, length("pr title", p.Title, 0, 200), length("pr body", p.Body, 0, 16000),
			when(!strings.HasPrefix(p.URL, "https://") || len(p.URL) > 2048, "pr url %q", p.URL))
	}

	for _, err := range errs {
		if err != nil {
			return err
		}
	}

	return nil
}

func when(bad bool, format string, args ...any) error {
	if bad {
		return fmt.Errorf(format, args...)
	}

	return nil
}

func length(field, s string, minLen, maxLen int) error {
	n := utf8.RuneCountInString(s)

	return when(n < minLen || n > maxLen || s != strings.TrimSpace(s), "%s: %d characters", field, n)
}

func texts(field string, ss []string, maxCount, maxLen int) error {
	if len(ss) > maxCount {
		return fmt.Errorf("%s: %d entries", field, len(ss))
	}

	for _, s := range ss {
		if err := length(field, s, 1, maxLen); err != nil {
			return err
		}
	}

	return nil
}
