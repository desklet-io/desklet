package report

import (
	"encoding/json"
	"slices"
	"strings"
)

var outcomes = []string{OutcomeDone, OutcomePartial, OutcomeBlocked}

type Error struct {
	Problems []string
}

func (e *Error) Error() string {
	return strings.Join(e.Problems, "; ")
}

type rawAgent struct {
	Outcome      json.RawMessage `json:"outcome"`
	Summary      json.RawMessage `json:"summary"`
	WorthKnowing json.RawMessage `json:"worth_knowing"`
	How          json.RawMessage `json:"how"`
	Changes      json.RawMessage `json:"changes"`
	Diagram      json.RawMessage `json:"diagram"`
	Checks       json.RawMessage `json:"checks"`
	Remarks      json.RawMessage `json:"remarks"`
	Questions    json.RawMessage `json:"questions"`
	PullRequest  json.RawMessage `json:"pull_request"`
	Attention    json.RawMessage `json:"attention"`
}

type rawChanges struct {
	Overview json.RawMessage `json:"overview"`
	Files    json.RawMessage `json:"files"`
	Flows    json.RawMessage `json:"flows"`
}

type rawAttention struct {
	Signals json.RawMessage `json:"signals"`
}

func Extract(reply string) (Agent, error) {
	text, ok := object(reply)
	if !ok {
		return Agent{}, &Error{Problems: []string{"no JSON object found"}}
	}

	var raw rawAgent
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		return Agent{}, &Error{Problems: []string{"invalid JSON: " + err.Error()}}
	}

	a := Agent{
		Outcome:      str(raw.Outcome),
		Summary:      str(raw.Summary),
		WorthKnowing: list[string](raw.WorthKnowing),
		How:          list[string](raw.How),
		Checks:       list[Check](raw.Checks),
		Remarks:      list[Remark](raw.Remarks),
		Questions:    list[string](raw.Questions),
		PullRequest:  one[PullRequest](raw.PullRequest),
		Diagram:      diagram(raw.Diagram),
	}

	if ch := one[rawChanges](raw.Changes); ch != nil {
		a.Overview = str(ch.Overview)
		a.Files = list[AgentFile](ch.Files)
		a.Flows = list[Flow](ch.Flows)
	}

	if at := one[rawAttention](raw.Attention); at != nil {
		a.Signals = list[Signal](at.Signals)
	}

	var problems []string
	if a.Summary == "" {
		problems = append(problems, `"summary" is missing`)
	}
	if !slices.Contains(outcomes, a.Outcome) {
		problems = append(problems, `"outcome" must be "done", "partial" or "blocked"`)
	}
	if len(problems) > 0 {
		return Agent{}, &Error{Problems: problems}
	}

	return a, nil
}

func object(reply string) (string, bool) {
	if block, ok := lastFence(reply); ok {
		return block, true
	}

	start := strings.IndexByte(reply, '{')
	if start < 0 {
		return "", false
	}

	if end := matching(reply[start:]); end > 0 {
		return reply[start : start+end+1], true
	}

	return reply[start:], true
}

func lastFence(reply string) (string, bool) {
	var block strings.Builder
	last, inside, found := "", false, false

	for line := range strings.Lines(reply) {
		trimmed := strings.TrimSpace(line)

		switch {
		case !inside && strings.HasPrefix(trimmed, "```") &&
			strings.EqualFold(strings.TrimSpace(strings.TrimLeft(trimmed, "`")), "json"):
			inside = true
			block.Reset()
		case inside && strings.HasPrefix(trimmed, "```"):
			inside, last, found = false, block.String(), true
		case inside:
			block.WriteString(line)
		}
	}

	return last, found
}

func matching(s string) int {
	depth, inString, escaped := 0, false, false

	for i := 0; i < len(s); i++ {
		c := s[i]

		switch {
		case escaped:
			escaped = false
		case inString && c == '\\':
			escaped = true
		case c == '"':
			inString = !inString
		case inString:
		case c == '{':
			depth++
		case c == '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}

	return -1
}

func str(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}

	return clean(s)
}

func one[T any](raw json.RawMessage) *T {
	var v T
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil {
		return nil
	}

	return &v
}

func list[T any](raw json.RawMessage) []T {
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}

	out := make([]T, 0, len(items))
	for _, item := range items {
		if v := one[T](item); v != nil {
			out = append(out, *v)
		}
	}

	return out
}

func diagram(raw json.RawMessage) *Diagram {
	var d struct {
		Nodes json.RawMessage `json:"nodes"`
		Edges json.RawMessage `json:"edges"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &d) != nil {
		return nil
	}

	return &Diagram{Nodes: list[Node](d.Nodes), Edges: list[[]string](d.Edges)}
}
