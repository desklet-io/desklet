package report

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	nodeID       = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)
	checkResults = []string{CheckPassed, CheckFailed, CheckNotRun}
	remarkStatus = []string{RemarkAddressed, RemarkNotAddressed}
)

func Clean(a Agent) (cleaned Agent, dropped []string) {
	drop := func(format string, args ...any) {
		dropped = append(dropped, fmt.Sprintf(format, args...))
	}

	a.Summary = cut(a.Summary, maxText)
	a.Overview = cut(a.Overview, maxText)
	a.WorthKnowing = lines(a.WorthKnowing, maxWorth, maxWorthLine)
	a.How = lines(a.How, maxHow, maxLine)
	a.Questions = lines(a.Questions, maxQuestions, maxLine)

	a.Files = cleanFiles(a.Files)
	a.Flows = cleanFlows(a.Flows)
	a.Diagram = cleanDiagram(a.Diagram, drop)
	a.Checks = cleanChecks(a.Checks, drop)
	a.Remarks = cleanRemarks(a.Remarks, drop)
	a.PullRequest = cleanPullRequest(a.PullRequest, drop)

	for i := range a.Signals {
		s := &a.Signals[i]
		s.Kind, s.Detail = clean(s.Kind), clean(s.Detail)
		for j := range s.Paths {
			s.Paths[j] = cleanPath(s.Paths[j])
		}
	}

	return a, dropped
}

func lines(ss []string, maxCount, maxLen int) []string {
	var out []string
	for _, s := range ss {
		if s = cut(s, maxLen); s != "" && len(out) < maxCount {
			out = append(out, s)
		}
	}

	return out
}

func cleanFiles(files []AgentFile) []AgentFile {
	var out []AgentFile
	for _, f := range files {
		f.Path, f.Purpose, f.Note = cleanPath(f.Path), cut(f.Purpose, maxLine), cut(f.Note, maxLine)
		if f.Path != "" {
			out = append(out, f)
		}
	}

	return out
}

func cleanFlows(flows []Flow) []Flow {
	var out []Flow
	for _, f := range flows {
		f.Name, f.What = cut(f.Name, maxFlowName), cut(f.What, maxLine)
		if f.Name != "" && len(out) < maxFlows {
			out = append(out, f)
		}
	}

	return out
}

func cleanDiagram(d *Diagram, drop func(string, ...any)) *Diagram {
	if d == nil || len(d.Nodes) == 0 {
		return nil
	}

	ids := make(map[string]bool, len(d.Nodes))
	nodes := make([]Node, 0, len(d.Nodes))

	for _, n := range d.Nodes {
		n.ID, n.Label = clean(n.ID), cut(n.Label, maxLabel)
		if !nodeID.MatchString(n.ID) || ids[n.ID] {
			drop("diagram: node id %q is invalid or repeated", n.ID)
			return nil
		}
		ids[n.ID] = true

		if n.Label == "" {
			drop("diagram: node %q has no label", n.ID)
			continue
		}

		if len(nodes) == maxNodes {
			drop("diagram: node %q is past %d nodes", n.ID, maxNodes)
			continue
		}

		nodes = append(nodes, n)
	}

	known := make(map[string]bool, len(nodes))
	for _, n := range nodes {
		known[n.ID] = true
	}

	edges := make([][]string, 0, len(d.Edges))
	for _, e := range d.Edges {
		switch {
		case len(e) != 2 || !known[clean(e[0])] || !known[clean(e[1])]:
			drop("diagram: edge %q names an unknown node", strings.Join(e, "→"))
		case clean(e[0]) == clean(e[1]):
			drop("diagram: edge %q joins a node to itself", strings.Join(e, "→"))
		case len(edges) == maxEdges:
			drop("diagram: edge %q is past %d edges", strings.Join(e, "→"), maxEdges)
		default:
			edges = append(edges, []string{clean(e[0]), clean(e[1])})
		}
	}

	if len(nodes) == 0 {
		return nil
	}

	return &Diagram{Nodes: nodes, Edges: edges}
}

func cleanChecks(checks []Check, drop func(string, ...any)) []Check {
	var out []Check
	for _, c := range checks {
		c.Name, c.Command, c.Result = cut(c.Name, maxCheckName), cut(c.Command, maxCommand), clean(c.Result)

		switch {
		case c.Name == "":
			drop("checks: a check has no name")
		case !slices.Contains(checkResults, c.Result):
			drop("checks: %q has result %q", c.Name, c.Result)
		case len(out) == maxChecks:
			drop("checks: %q is past %d checks", c.Name, maxChecks)
		default:
			out = append(out, c)
		}
	}

	return out
}

func cleanRemarks(remarks []Remark, drop func(string, ...any)) []Remark {
	var out []Remark
	seen := make(map[string]bool, len(remarks))

	for _, m := range remarks {
		m.ID, m.Status, m.Note = clean(m.ID), clean(m.Status), cut(m.Note, maxNote)

		switch {
		case !strings.HasPrefix(m.ID, "rmk_") || seen[m.ID]:
			drop("remarks: id %q is invalid or repeated", m.ID)
		case !slices.Contains(remarkStatus, m.Status):
			drop("remarks: %s has status %q", m.ID, m.Status)
		case len(out) == maxRemarks:
			drop("remarks: %s is past %d remarks", m.ID, maxRemarks)
		default:
			seen[m.ID] = true
			out = append(out, m)
		}
	}

	return out
}

func cleanPullRequest(p *PullRequest, drop func(string, ...any)) *PullRequest {
	if p == nil {
		return nil
	}

	url := clean(p.URL)
	if !strings.HasPrefix(url, "https://") || len(url) > maxPRURL {
		drop("pull_request: url %q is not an https:// URL", url)
		return nil
	}

	return &PullRequest{Title: cut(p.Title, maxPRTitle), Body: cut(p.Body, maxPRBody), URL: url}
}
