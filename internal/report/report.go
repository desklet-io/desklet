package report

import (
	"strings"
	"unicode/utf8"
)

const (
	Schema = 1

	MaxBytes = 256 << 10
	MaxFiles = 2000

	maxText      = 4000
	maxLine      = 1000
	maxHow       = 30
	maxWorth     = 3
	maxWorthLine = 500
	maxFlows     = 30
	maxFlowName  = 64
	maxNodes     = 40
	maxEdges     = 80
	maxLabel     = 64
	maxChecks    = 30
	maxCheckName = 200
	maxCommand   = 500
	maxRemarks   = 50
	maxNote      = 2000
	maxQuestions = 20
	maxPRTitle   = 200
	maxPRBody    = 16000
	maxPRURL     = 2048
)

const (
	OutcomeDone    = "done"
	OutcomePartial = "partial"
	OutcomeBlocked = "blocked"

	RemarkAddressed    = "addressed"
	RemarkNotAddressed = "not addressed"

	CheckPassed = "passed"
	CheckFailed = "failed"
	CheckNotRun = "not run"
)

type Report struct {
	Schema       int          `json:"schema"`
	Asked        string       `json:"asked"`
	Outcome      string       `json:"outcome"`
	Summary      string       `json:"summary"`
	WorthKnowing []string     `json:"worth_knowing,omitempty"`
	How          []string     `json:"how,omitempty"`
	Changes      Changes      `json:"changes,omitzero"`
	Attention    Attention    `json:"attention"`
	Diagram      *Diagram     `json:"diagram,omitempty"`
	Checks       []Check      `json:"checks,omitempty"`
	Remarks      []Remark     `json:"remarks,omitempty"`
	Questions    []string     `json:"questions,omitempty"`
	PullRequest  *PullRequest `json:"pull_request,omitempty"`
}

type Changes struct {
	Overview string `json:"overview,omitempty"`
	Files    []File `json:"files,omitempty"`
	Flows    []Flow `json:"flows,omitempty"`
}

type File struct {
	Path    string   `json:"path"`
	Status  string   `json:"status"`
	Added   int      `json:"added"`
	Removed int      `json:"removed"`
	Flags   []string `json:"flags,omitempty"`
	Purpose string   `json:"purpose,omitempty"`
	Note    string   `json:"note,omitempty"`
}

type Flow struct {
	Name string `json:"name"`
	What string `json:"what,omitempty"`
}

type Attention struct {
	Level   string   `json:"level"`
	Signals []Signal `json:"signals,omitempty"`
}

type Signal struct {
	Kind   string   `json:"kind"`
	Level  string   `json:"level,omitempty"`
	Detail string   `json:"detail,omitempty"`
	Paths  []string `json:"paths,omitempty"`
}

type Diagram struct {
	Nodes []Node     `json:"nodes"`
	Edges [][]string `json:"edges"`
}

type Node struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Changed bool   `json:"changed"`
}

type Check struct {
	Name    string `json:"name"`
	Command string `json:"command,omitempty"`
	Result  string `json:"result"`
}

type Remark struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Note   string `json:"note,omitempty"`
}

type PullRequest struct {
	Title string `json:"title,omitempty"`
	Body  string `json:"body,omitempty"`
	URL   string `json:"url"`
}

type Agent struct {
	Outcome      string
	Summary      string
	WorthKnowing []string
	How          []string
	Overview     string
	Files        []AgentFile
	Flows        []Flow
	Diagram      *Diagram
	Checks       []Check
	Remarks      []Remark
	Questions    []string
	PullRequest  *PullRequest
	Signals      []Signal
}

type AgentFile struct {
	Path    string `json:"path"`
	Purpose string `json:"purpose"`
	Note    string `json:"note"`
}

func clean(s string) string {
	return strings.TrimSpace(Visible(cleanPath(s)))
}

func cleanPath(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ToValidUTF8(s, "�"), "\x00", ""))
}

func Visible(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069, r >= 0x200B && r <= 0x200F, r >= 0x80 && r <= 0x9F:
			return -1
		default:
			return r
		}
	}, s)
}

func cut(s string, n int) string {
	s = clean(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}

	return strings.TrimSpace(string([]rune(s)[:n-1])) + "…"
}
