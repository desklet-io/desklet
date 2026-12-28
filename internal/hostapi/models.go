package hostapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

const (
	KindStart   = "start"
	KindCancel  = "cancel"
	KindMessage = "message"
	KindAnswer  = "answer"
	KindAsk     = "ask"
	KindApply   = "apply"
	KindDiscard = "discard"
	KindRemove  = "remove"

	KindDeliver      = "deliver"
	KindDeleteBranch = "delete_branch"
)

const (
	FeatureCopy       = "copy"
	FeatureRemove     = "remove"
	FeatureStopAsking = "stop_asking"
	FeatureAuthors    = "authors"
	FeatureDeliver    = "deliver"

	FeatureAgentAccess = "agent_access"
	FeatureDeskOnly    = "desk_only"
)

const (
	ServerFeatureHead     = "head"
	ServerFeatureResults  = "results"
	ServerFeatureWithdraw = "withdraw"
	ServerFeaturePRs      = "pull_requests"

	ServerFeatureFolderQuestion = "folder_question"
)

const Protocol = 1

var ServerFeatures = []string{ServerFeatureHead, ServerFeatureResults, ServerFeatureWithdraw, ServerFeaturePRs,
	ServerFeatureFolderQuestion}

const (
	AckApplied     = "applied"
	AckDropped     = "dropped"
	AckUnsupported = "unsupported"
)

var ErrUnknownKind = errors.New("unknown command kind")

type Ack struct {
	Seq    int64  `json:"seq"`
	Result string `json:"result"`
	Reason string `json:"reason,omitempty"`
}

type State struct {
	Name       string    `json:"name"`
	Platform   string    `json:"platform"`
	OSVersion  string    `json:"os_version"`
	AppVersion string    `json:"app_version"`
	Protection string    `json:"protection"`
	Network    string    `json:"network"`
	Features   []string  `json:"features"`
	MaxRuns    int       `json:"max_runs"`
	Runtimes   []Runtime `json:"runtimes"`
	Folders    []Folder  `json:"folders"`
	Git        *GitState `json:"git,omitempty"`
	GH         string    `json:"gh,omitempty"`
}

type GitState struct {
	Version string `json:"version"`
}

type Runtime struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Version        string    `json:"version"`
	SignedIn       bool      `json:"signed_in"`
	Protection     string    `json:"protection"`
	Models         []Model   `json:"models"`
	DefaultEfforts []Choice  `json:"default_efforts"`
	DefaultModel   string    `json:"default_model,omitempty"`
	Payments       []Payment `json:"payments,omitempty"`

	FullAccess *FullAccess `json:"full_access,omitempty"`
}

type FullAccess struct {
	Allowed        bool     `json:"allowed"`
	SignedIn       bool     `json:"signed_in"`
	Models         []Model  `json:"models"`
	DefaultEfforts []Choice `json:"default_efforts"`
	DefaultModel   string   `json:"default_model,omitempty"`
}

type Payment struct {
	Kind           string   `json:"kind"`
	Ready          bool     `json:"ready"`
	Models         []Model  `json:"models"`
	DefaultEfforts []Choice `json:"default_efforts"`
	DefaultModel   string   `json:"default_model,omitempty"`
}

type Model struct {
	Value   string   `json:"value"`
	Name    string   `json:"name"`
	Efforts []Choice `json:"efforts"`
}

type Choice struct {
	Value string `json:"value"`
	Name  string `json:"name"`
}

type Folder struct {
	Path      string `json:"path"`
	Label     string `json:"label"`
	Git       bool   `json:"git"`
	Worktrees bool   `json:"worktrees"`
	Own       bool   `json:"own,omitempty"`
	Deliver   string `json:"deliver"`

	Branches *Branches `json:"branches,omitempty"`
}

type Branches struct {
	Names   []string `json:"names"`
	Head    string   `json:"head"`
	Default string   `json:"default,omitempty"`
}

type StateResult struct {
	Host    HostRef     `json:"host"`
	Folders []FolderRef `json:"folders"`
	Server  Server      `json:"server"`
}

type Server struct {
	Version  string   `json:"version"`
	Protocol int      `json:"protocol"`
	Features []string `json:"features"`
}

type HostRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type FolderRef struct {
	ID   string `json:"id"`
	Path string `json:"path"`
}

type SyncResult struct {
	Commands []Command `json:"commands"`
	Cursor   int64     `json:"cursor"`
	Head     int64     `json:"head"`
}

type Command struct {
	Seq       int64           `json:"seq"`
	Kind      string          `json:"kind"`
	Run       string          `json:"run"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"created_at"`
}

func (c Command) Decode() (any, error) {
	var v any
	switch c.Kind {
	case KindStart:
		v = &Start{}
	case KindCancel:
		v = &Cancel{}
	case KindMessage:
		v = &Message{}
	case KindAnswer:
		v = &Answer{}
	case KindAsk:
		v = &Ask{}
	case KindApply, KindDiscard:
		v = &CopyCommand{Kind: c.Kind}
	case KindRemove:
		v = &RemoveCommand{}
	case KindDeliver:
		v = &DeliverCommand{}
	case KindDeleteBranch:
		v = &DeleteBranchCommand{}
	default:
		return nil, fmt.Errorf("command %d: %w %q", c.Seq, ErrUnknownKind, c.Kind)
	}

	if err := json.Unmarshal(c.Payload, v); err != nil {
		return nil, fmt.Errorf("command %d: decode %s: %w", c.Seq, c.Kind, err)
	}
	return v, nil
}

type Start struct {
	Run         string    `json:"run"`
	Attempt     int       `json:"attempt"`
	Task        Task      `json:"task"`
	Queue       *Queue    `json:"queue"`
	Inputs      []string  `json:"inputs"`
	References  []string  `json:"references"`
	Agent       Agent     `json:"agent"`
	Resume      *Resume   `json:"resume"`
	Returned    *Returned `json:"returned"`
	FollowUp    *FollowUp `json:"followUp"`
	Merge       *Merge    `json:"merge"`
	Recovered   string    `json:"recovered,omitempty"`
	PullRequest *StartPR  `json:"pull_request,omitempty"`
}

// StartPR is a follow-up on a pull request Desklet opened; the copy starts at the head of its branch
type StartPR struct {
	Delivery string `json:"delivery"`
	Number   int    `json:"number"`
	Target   string `json:"target"`
}

type Task struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Instruction string `json:"instruction"`
	From        Author `json:"from"`
	StartBranch string `json:"start_branch"`
}

type Merge struct {
	Delivery  string `json:"delivery"`
	Set       string `json:"set"`
	Target    string `json:"target"`
	TargetSHA string `json:"target_sha"`
	SourceSHA string `json:"source_sha"`
}

type Author struct {
	Role string `json:"role"`
	Name string `json:"name"`
}

type Queue struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Instruction string `json:"instruction"`
}

type Agent struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Folder   string         `json:"folder"`
	Runtime  string         `json:"runtime"`
	Options  map[string]any `json:"options"`
	Mode     string         `json:"mode"`
	WorkLog  string         `json:"workLog"`
	DeskOnly bool           `json:"desk_only"`
}

type Resume struct {
	Session string `json:"session"`
}

type FollowUp struct {
	Text        string   `json:"text"`
	From        Author   `json:"from"`
	Attachments []string `json:"attachments"`
	Remarks     []Remark `json:"remarks"`
}

type Returned struct {
	Comment string   `json:"comment"`
	From    Author   `json:"from"`
	Remarks []Remark `json:"remarks"`
}

type Remark struct {
	ID     string `json:"id"`
	Text   string `json:"text"`
	Anchor Anchor `json:"anchor"`
	From   Author `json:"from"`
}

type Ask struct {
	Run      string   `json:"run"`
	Task     AskTask  `json:"task"`
	About    AskAbout `json:"about"`
	Resume   Resume   `json:"resume"`
	Question Remark   `json:"question"`
	Agent    Agent    `json:"agent"`
}

type AskTask struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	StartBranch string `json:"start_branch"`
}

type AskAbout struct {
	Run     string `json:"run"`
	Attempt int    `json:"attempt"`
}

const (
	AnchorReport  = "report"
	AnchorLines   = "lines"
	AnchorItem    = "item"
	AnchorStep    = "step"
	AnchorMessage = "message"
)

// Anchor has an empty Type when the server sent a type or shape this host does not know; Raw keeps it either way.
type Anchor struct {
	Type    string
	Pointer string
	Path    string
	Side    string
	Start   int
	End     int
	Item    string
	Seq     int
	Message string
	Point   string
	Lines   string
	Quote   string
	Prefix  string
	Suffix  string
	Raw     json.RawMessage
}

func (a *Anchor) UnmarshalJSON(b []byte) error {
	*a = Anchor{Raw: slices.Clone(b)}

	var v struct {
		Type    string `json:"type"`
		Pointer string `json:"pointer"`
		Path    string `json:"path"`
		Side    string `json:"side"`
		Start   int    `json:"start"`
		End     int    `json:"end"`
		Item    string `json:"item"`
		Seq     int    `json:"seq"`
		Message string `json:"message"`
		Point   string `json:"point"`
		Lines   string `json:"lines"`
		Quote   string `json:"quote"`
		Prefix  string `json:"prefix"`
		Suffix  string `json:"suffix"`
	}
	if json.Unmarshal(b, &v) != nil {
		return nil
	}

	known := false
	switch v.Type {
	case AnchorReport:
		known = v.Pointer != ""
	case AnchorLines:
		known = v.Path != "" && (v.Side == "new" || v.Side == "old") && v.Start > 0 && v.End >= v.Start
	case AnchorItem:
		known = v.Item != ""
	case AnchorStep:
		known = v.Seq > 0
	case AnchorMessage:
		known = v.Message != "" && (v.Start == 0 && v.End == 0 || v.Start > 0 && v.End >= v.Start)
	}
	if !known {
		return nil
	}

	*a = Anchor{Type: v.Type, Pointer: v.Pointer, Path: v.Path, Side: v.Side, Start: v.Start, End: v.End, Item: v.Item,
		Seq: v.Seq, Message: v.Message, Point: v.Point, Lines: v.Lines, Quote: v.Quote, Prefix: v.Prefix, Suffix: v.Suffix, Raw: a.Raw}
	return nil
}

type CopyCommand struct {
	Kind   string `json:"-"`
	Run    string `json:"run"`
	Task   string `json:"task"`
	Folder string `json:"folder"`
}

type RemoveCommand struct {
	Folder string `json:"folder"`
}

type CopyReq struct {
	State    string   `json:"state"`
	Files    []string `json:"files,omitempty"`
	Error    string   `json:"error,omitempty"`
	Staged   bool     `json:"staged,omitempty"`
	Unstaged []string `json:"unstaged,omitempty"`
}

type Cancel struct {
	Run string `json:"run"`
}

type Message struct {
	Run     string      `json:"run"`
	Message TaskMessage `json:"message"`
}

type TaskMessage struct {
	ID          string   `json:"id"`
	Text        string   `json:"text"`
	From        Author   `json:"from"`
	Attachments []string `json:"attachments"`
	Remarks     []Remark `json:"remarks"`
}

type Answer struct {
	Run     string      `json:"run"`
	Request string      `json:"request"`
	Ref     string      `json:"ref"`
	From    Author      `json:"from"`
	Answer  AnswerValue `json:"answer"`
}

type AnswerValue struct {
	Option     string `json:"option,omitempty"`
	Text       string `json:"text,omitempty"`
	StopAsking bool   `json:"stop_asking,omitempty"`
}

type RunStateReq struct {
	State            string         `json:"state"`
	Error            string         `json:"error,omitempty"`
	RuntimeSessionID string         `json:"runtime_session_id,omitempty"`
	Branch           string         `json:"branch,omitempty"`
	StatusText       string         `json:"status_text,omitempty"`
	Usage            map[string]any `json:"usage,omitempty"`
	Answer           string         `json:"answer,omitempty"`
	ErrorKind        string         `json:"error_kind,omitempty"`
	LimitResetAt     *time.Time     `json:"limit_reset_at,omitempty"`
	Resumed          *bool          `json:"resumed,omitempty"`
}

type Event struct {
	Seq     int
	Kind    string
	Payload any
	At      time.Time
}

func (e Event) MarshalJSON() ([]byte, error) {
	return Marshal(struct {
		Seq     int    `json:"seq"`
		Kind    string `json:"kind"`
		Payload any    `json:"payload"`
		At      string `json:"at"`
	}{e.Seq, e.Kind, e.Payload, e.At.UTC().Format("2006-01-02T15:04:05.000Z07:00")})
}

func Marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

type EventsResult struct {
	Stored  int  `json:"stored"`
	Dropped int  `json:"dropped"`
	Capped  bool `json:"capped"`
}

type RequestReq struct {
	Ref   string      `json:"ref"`
	Kind  string      `json:"kind"`
	Title string      `json:"title"`
	Body  RequestBody `json:"body"`
}

type RequestBody struct {
	Tool    string     `json:"tool"`
	Command string     `json:"command,omitempty"`
	Paths   []Location `json:"paths,omitempty"`
	Text    string     `json:"text,omitempty"`
	Options []Option   `json:"options"`
}

type Location struct {
	Path    string `json:"path"`
	Line    int    `json:"line,omitempty"`
	Outside bool   `json:"outside,omitempty"`
}

type Option struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Kind  string `json:"kind"`
}

type RequestResult struct {
	ID    string `json:"id"`
	State string `json:"state"`
}
