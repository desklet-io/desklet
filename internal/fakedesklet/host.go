package fakedesklet

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/mod/semver"
)

const (
	HostPrefix       = "/api/host/v1"
	HostScope        = "host"
	RunHeader        = "X-Desklet-Run"
	SessionHeader    = "X-Desklet-Host-Session"
	MinVersionHeader = "X-Desklet-Min-Version"

	RunStarting = "starting"
	RunRunning  = "running"
	RunWaiting  = "waiting"
	RunFinished = "finished"
	RunFailed   = "failed"
	RunCanceled = "canceled"

	RequestPending   = "pending"
	RequestAnswered  = "answered"
	RequestExpired   = "expired"
	RequestWithdrawn = "withdrawn"

	maxPayload = 16 << 10
	maxUsage   = 4 << 10
)

var (
	runtimeIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,31}$`)
	eventKinds  = []string{"message", "tool", "plan", "request", "status", "error", "usage"}
	optionKinds = []string{"allow_once", "allow_always", "reject_once", "reject_always"}
)

type HostState struct {
	Name       string        `json:"name"`
	Platform   string        `json:"platform"`
	OSVersion  string        `json:"os_version"`
	AppVersion string        `json:"app_version"`
	Protection string        `json:"protection"`
	Network    string        `json:"network"`
	Features   []string      `json:"features"`
	MaxRuns    int           `json:"max_runs"`
	Runtimes   []HostRuntime `json:"runtimes"`
	Folders    []HostFolder  `json:"folders"`
	Git        *HostGit      `json:"git"`
	GH         string        `json:"gh"`
}

type HostGit struct {
	Version string `json:"version"`
}

type HostRuntime struct {
	ID             string        `json:"id"`
	Name           string        `json:"name"`
	Version        string        `json:"version"`
	SignedIn       bool          `json:"signed_in"`
	Protection     string        `json:"protection"`
	Models         []HostModel   `json:"models"`
	DefaultEfforts []HostChoice  `json:"default_efforts"`
	DefaultModel   string        `json:"default_model,omitempty"`
	Payments       []HostPayment `json:"payments,omitempty"`

	FullAccess *HostFullAccess `json:"full_access,omitempty"`
}

type HostFullAccess struct {
	Allowed        bool         `json:"allowed"`
	SignedIn       bool         `json:"signed_in"`
	Models         []HostModel  `json:"models"`
	DefaultEfforts []HostChoice `json:"default_efforts"`
	DefaultModel   string       `json:"default_model,omitempty"`
}

type HostPayment struct {
	Kind           string       `json:"kind"`
	Ready          bool         `json:"ready"`
	Models         []HostModel  `json:"models"`
	DefaultEfforts []HostChoice `json:"default_efforts"`
	DefaultModel   string       `json:"default_model,omitempty"`
}

type HostModel struct {
	Value   string       `json:"value"`
	Name    string       `json:"name"`
	Efforts []HostChoice `json:"efforts"`
}

type HostChoice struct {
	Value string `json:"value"`
	Name  string `json:"name"`
}

type HostFolder struct {
	Path      string `json:"path"`
	Label     string `json:"label"`
	Git       bool   `json:"git"`
	Worktrees bool   `json:"worktrees"`
	Own       bool   `json:"own"`
	Deliver   string `json:"deliver"`

	Branches *FolderBranches `json:"branches"`
}

type FolderBranches struct {
	Names   []string `json:"names"`
	Head    string   `json:"head"`
	Default string   `json:"default"`
}

type RunGit struct {
	Branches   []string          `json:"branches"`
	Tips       map[string]string `json:"tips"`
	Head       string            `json:"head"`
	BaseBranch string            `json:"base_branch"`
	Remote     struct {
		Name   string `json:"name"`
		GitHub bool   `json:"github"`
	} `json:"remote"`
}

type Command struct {
	Seq       int64           `json:"seq"`
	Kind      string          `json:"kind"`
	Run       string          `json:"run"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"created_at"`
}

type StartRun struct {
	Run        string        `json:"run"`
	Attempt    int           `json:"attempt"`
	Task       StartTask     `json:"task"`
	Queue      *StartQueue   `json:"queue"`
	Inputs     []string      `json:"inputs"`
	References []string      `json:"references"`
	Agent      StartAgent    `json:"agent"`
	Resume     *StartResume  `json:"resume"`
	Returned   *StartComment `json:"returned"`
	FollowUp   *FollowUp     `json:"followUp"`
	Merge      *StartMerge   `json:"merge,omitempty"`
	Recovered  string        `json:"recovered,omitempty"`
}

type StartMerge struct {
	Delivery  string `json:"delivery"`
	Set       string `json:"set"`
	Target    string `json:"target"`
	TargetSHA string `json:"target_sha"`
	SourceSHA string `json:"source_sha"`
}

type FollowUp struct {
	Text        string   `json:"text"`
	From        From     `json:"from"`
	Attachments []string `json:"attachments"`
}

type StartTask struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Instruction string `json:"instruction"`
	From        From   `json:"from"`
	StartBranch string `json:"start_branch,omitempty"`
}

type From struct {
	Role string `json:"role"`
	Name string `json:"name"`
}

type StartQueue struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Instruction string `json:"instruction"`
}

type StartAgent struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Folder   string         `json:"folder"`
	Runtime  string         `json:"runtime"`
	Options  map[string]any `json:"options"`
	Mode     string         `json:"mode"`
	WorkLog  string         `json:"workLog"`
	DeskOnly bool           `json:"desk_only,omitempty"`
}

type StartResume struct {
	Session string `json:"session"`
}

type StartComment struct {
	Comment string   `json:"comment"`
	From    From     `json:"from"`
	Remarks []Remark `json:"remarks"`
}

type Remark struct {
	ID     string          `json:"id"`
	Text   string          `json:"text"`
	Anchor json.RawMessage `json:"anchor"`
	From   From            `json:"from"`
}

type Message struct {
	ID          string   `json:"id"`
	Text        string   `json:"text"`
	From        From     `json:"from"`
	Attachments []string `json:"attachments"`
}

type RunEvent struct {
	Seq     int             `json:"seq"`
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload"`
	At      time.Time       `json:"at"`
}

type RunRequest struct {
	ID     string
	Ref    string
	Kind   string
	Title  string
	Body   json.RawMessage
	State  string
	Option string
	Text   string
}

type AnswerValue struct {
	Option     string `json:"option,omitempty"`
	Text       string `json:"text,omitempty"`
	StopAsking bool   `json:"stop_asking,omitempty"`
}

type FolderRef struct {
	ID   string `json:"id"`
	Path string `json:"path"`
}

type Post struct {
	Route string
	Body  json.RawMessage
}

type RunView struct {
	State        string
	SessionID    string
	Branch       string
	Error        string
	ErrorKind    string
	LimitResetAt time.Time
	Resumed      *bool
	StatusText   string
	Usage        json.RawMessage
	Events       []RunEvent
	Requests     []RunRequest
	Posts        []Post
	Ask          bool
	Base         string
	Files        []RunFile
	FilesChanged int
	Signals      []RunSignal
	Patch        []byte
	ReportID     string
	Report       json.RawMessage
	Answer       string
	Copy         CopyView
	Git          *RunGit
}

type host struct {
	id       string
	conn     *connection
	state    *HostState
	reports  int
	folders  map[string]string
	seq      int64
	commands []Command
	acked    map[int64]bool
	acks     []int64
	results  map[int64]Ack
	session  string
	secret   string
}

type Ack struct {
	Seq    int64  `json:"seq"`
	Result string `json:"result"`
	Reason string `json:"reason,omitempty"`
}

var ackResults = []string{"applied", "dropped", "unsupported"}

type run struct {
	RunView
	id, hostID, workLog string
	start               StartRun
	changed, refused    bool
}

func (s *Server) HostID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.currentHost(); h != nil {
		return h.id
	}
	return ""
}

func (s *Server) HostState() *HostState {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.currentHost()
	if h == nil || h.state == nil {
		return nil
	}
	st := *h.state
	return &st
}

func (s *Server) StateReports() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.currentHost(); h != nil {
		return h.reports
	}
	return 0
}

func (s *Server) FolderID(path string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.currentHost(); h != nil {
		return h.folders[path]
	}
	return ""
}

func (s *Server) IssueHostTokens() (access, refresh string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.newHost().conn
	return c.access, c.refresh
}

func (s *Server) DisconnectHost() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.currentHost(); h != nil {
		h.conn.revoked = true
		s.notify()
	}
}

func (s *Server) Commands() []Command {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.currentHost(); h != nil {
		return slices.Clone(h.commands)
	}
	return nil
}

func (s *Server) AckResult(seq int64) Ack {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.currentHost(); h != nil {
		return h.results[seq]
	}
	return Ack{}
}

func (s *Server) Acks() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.currentHost(); h != nil {
		return slices.Clone(h.acks)
	}
	return nil
}

// StartRun queues a start on the current host, filling empty fields; the agent's folder defaults to the first reported.
func (s *Server) StartRun(st StartRun) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.mustHost()

	if st.Run == "" {
		st.Run = s.nextID("run")
	}
	if st.Attempt == 0 {
		st.Attempt = 1
	}
	if st.Task.ID == "" {
		st.Task.ID = s.nextID("tsk")
	}
	if st.Task.From.Role == "" {
		st.Task.From = From{Role: "owner", Name: "Owner"}
	}
	st.Inputs = nonNil(st.Inputs)
	st.References = nonNil(st.References)
	if ret, ok := s.returned[st.Task.ID]; ok && st.Returned == nil {
		st.Returned = &ret
		delete(s.returned, st.Task.ID)
	}
	if st.Returned != nil && st.Returned.Remarks == nil {
		st.Returned.Remarks = []Remark{}
	}

	if st.Agent.ID == "" {
		st.Agent.ID = s.nextID("agt")
	}
	if st.Agent.Folder == "" && h.state != nil && len(h.state.Folders) > 0 {
		st.Agent.Folder = h.folders[defaultFolder(h.state.Folders).Path]
	}
	if st.Agent.Mode == "" {
		st.Agent.Mode = ModeAppend
	}
	if st.Agent.WorkLog == "" {
		st.Agent.WorkLog = "full"
	}
	if st.Agent.Options == nil {
		st.Agent.Options = map[string]any{}
	}

	s.runs[st.Run] = &run{
		id: st.Run, hostID: h.id, workLog: st.Agent.WorkLog, start: st, RunView: RunView{State: RunStarting},
	}
	s.enqueue(h, "start", st.Run, st)
	return st.Run
}

func (s *Server) EnqueueCommand(kind, runID string, payload any) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.mustHost()
	s.enqueue(h, kind, runID, payload)
	return h.seq
}

// CancelRun cancels the run as a person would: the run ends at once and the host gets a cancel.
func (s *Server) CancelRun(runID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.mustRun(runID)
	if !runEnded(r.State) {
		r.State = RunCanceled
		s.endRequests(r, RequestExpired)
	}
	s.enqueue(s.hostByID(r.hostID), "cancel", runID, struct {
		Run string `json:"run"`
	}{runID})
}

// SendMessage queues a reply; like the server, it moves a run waiting with no pending request back to running.
func (s *Server) SendMessage(runID string, m Message) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.mustRun(runID)
	m.ID = s.nextID("tmg")
	if m.From.Role == "" {
		m.From = From{Role: "owner", Name: "Owner"}
	}
	m.Attachments = nonNil(m.Attachments)
	if r.State == RunWaiting && pendingRequest(r) < 0 {
		r.State = RunRunning
	}
	s.enqueue(s.hostByID(r.hostID), "message", runID, struct {
		Run     string  `json:"run"`
		Message Message `json:"message"`
	}{runID, m})
	return m.ID
}

func (s *Server) Answer(runID, ref, option, text string) {
	s.answer(runID, ref, AnswerValue{Option: option, Text: text})
}

func (s *Server) AnswerStopAsking(runID, ref, option string) {
	s.answer(runID, ref, AnswerValue{Option: option, StopAsking: true})
}

func (s *Server) AnswerAs(runID, ref string, from From, a AnswerValue) {
	s.answerFrom(runID, ref, &from, a)
}

func (s *Server) answer(runID, ref string, a AnswerValue) {
	s.answerFrom(runID, ref, nil, a)
}

func (s *Server) answerFrom(runID, ref string, from *From, a AnswerValue) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.mustRun(runID)
	i := slices.IndexFunc(r.Requests, func(rq RunRequest) bool { return rq.Ref == ref })
	if i < 0 {
		panic("fakedesklet: no request " + ref + " on " + runID)
	}

	rq := &r.Requests[i]
	rq.State, rq.Option, rq.Text = RequestAnswered, a.Option, a.Text
	if r.State == RunWaiting {
		r.State = RunRunning
	}
	s.enqueue(s.hostByID(r.hostID), "answer", runID, struct {
		Run     string      `json:"run"`
		Request string      `json:"request"`
		Ref     string      `json:"ref"`
		From    *From       `json:"from,omitempty"`
		Answer  AnswerValue `json:"answer"`
	}{runID, rq.ID, ref, from, a})
}

// QuestionPending puts the run in waiting, as the agent's post_message of kind question does.
func (s *Server) QuestionPending(runID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.mustRun(runID); !runEnded(r.State) {
		r.State = RunWaiting
	}
}

func (s *Server) Run(runID string) RunView {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.mustRun(runID).RunView
	v.Events, v.Requests, v.Posts = slices.Clone(v.Events), slices.Clone(v.Requests), slices.Clone(v.Posts)
	v.Files, v.Signals, v.Patch = slices.Clone(v.Files), slices.Clone(v.Signals), slices.Clone(v.Patch)
	v.Copy.Files = slices.Clone(v.Copy.Files)
	return v
}

func (s *Server) hostRoutes(mux *http.ServeMux) {
	mux.HandleFunc("PUT "+HostPrefix+"/state", s.hostAuth(s.putState))
	mux.HandleFunc("GET "+HostPrefix+"/sync", s.hostAuth(s.sync))
	mux.HandleFunc("POST "+HostPrefix+"/commands/ack", s.hostAuth(s.ack))
	mux.HandleFunc("POST "+HostPrefix+"/runs/{run}/state", s.hostAuth(s.runState))
	mux.HandleFunc("POST "+HostPrefix+"/runs/{run}/events", s.hostAuth(s.runEvents))
	mux.HandleFunc("POST "+HostPrefix+"/runs/{run}/requests", s.hostAuth(s.runRequest))
	mux.HandleFunc("POST "+HostPrefix+"/runs/{run}/requests/{ref}/withdraw", s.hostAuth(s.withdrawRequest))
	mux.HandleFunc("POST "+HostPrefix+"/runs/{run}/changes", s.hostAuth(s.runChanges))
	mux.HandleFunc("PUT "+HostPrefix+"/runs/{run}/patch", s.hostAuth(s.runPatch))
	mux.HandleFunc("POST "+HostPrefix+"/runs/{run}/report", s.hostAuth(s.runReport))
	mux.HandleFunc("POST "+HostPrefix+"/runs/{run}/copy", s.hostAuth(s.runCopy))
	mux.HandleFunc("POST "+HostPrefix+"/deliveries/{delivery}/step", s.hostAuth(s.deliveryStep))
	mux.HandleFunc("POST "+HostPrefix+"/deliveries/{delivery}/source-delete", s.hostAuth(s.sourceDelete))
	mux.HandleFunc("POST "+HostPrefix+"/deliveries/{delivery}/pr", s.hostAuth(s.pullRequest))
	mux.HandleFunc("POST "+HostPrefix+"/merges", s.hostAuth(s.createMerge))
	mux.HandleFunc("PUT "+HostPrefix+"/merges/{set}/files/{n}/{side}", s.hostAuth(s.putMergeFile))
	mux.HandleFunc("POST "+HostPrefix+"/merges/{set}/complete", s.hostAuth(s.completeMerge))
	mux.HandleFunc("GET "+HostPrefix+"/merges/{set}/resolution", s.hostAuth(s.mergeResolution))
	mux.HandleFunc("GET "+HostPrefix+"/merges/{set}/files/{n}/result", s.hostAuth(s.mergeResult))
}

func (s *Server) hostAuth(h func(http.ResponseWriter, *http.Request, *host)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		hst, ok := s.hostByBearer(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			apiError(w, http.StatusUnauthorized, codeInvalidToken, "invalid token")
			return
		}

		s.mu.Lock()
		s.hostAgent = r.UserAgent()
		old := s.oldHost(r)
		s.mu.Unlock()
		if old {
			s.refuseOldHost(w)
			return
		}
		if !s.claimSession(w, r, hst) {
			return
		}
		h(w, r, hst)
	}
}

var sessionRe = regexp.MustCompile(`^\d{19}-[0-9A-Za-z]{1,44}$`)

func (s *Server) claimSession(w http.ResponseWriter, r *http.Request, h *host) bool {
	session := r.Header.Get(SessionHeader)
	if !sessionRe.MatchString(session) {
		apiError(w, http.StatusBadRequest, codeValidation, "missing or malformed host session")
		return false
	}

	s.mu.Lock()
	s.hostCalls++
	older := session < h.session
	if !older {
		h.session = session
	}
	s.mu.Unlock()

	if older {
		writeJSON(w, http.StatusConflict, struct {
			Message string `json:"message"`
			Code    int    `json:"code"`
			Retry   string `json:"retry"`
		}{"another computer is signed in as this one", codeReplaced, "replaced"})
		return false
	}
	return true
}

// ReplaceHostSession acts as a second process with the same credentials that started later.
func (s *Server) ReplaceHostSession() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mustHost().session = "9999999999999999999-other"
	s.notify()
}

func (s *Server) HostCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hostCalls
}

func (s *Server) SetHostMinVersion(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hostMin = v
	s.notify()
}

func (s *Server) HostUserAgent() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hostAgent
}

func (s *Server) oldHost(r *http.Request) bool {
	if s.hostMin == "" {
		return false
	}

	rest, _ := strings.CutPrefix(r.UserAgent(), "desklet/")
	v, _, _ := strings.Cut(rest, " ")
	if !strings.HasPrefix(v, "v") {
		v = "v" + v
	}
	return !semver.IsValid(v) || semver.Compare(v, "v"+strings.TrimPrefix(s.hostMin, "v")) < 0
}

func (s *Server) refuseOldHost(w http.ResponseWriter) {
	s.mu.Lock()
	w.Header().Set(MinVersionHeader, s.hostMin)
	s.mu.Unlock()
	apiError(w, http.StatusUpgradeRequired, codeUpdateRequired, "update desklet on this computer")
}

func (s *Server) hostByBearer(r *http.Request) (*host, bool) {
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.connByAccess(tok)
	if tok == "" || c == nil || c.host == nil {
		return nil, false
	}
	return c.host, true
}

func (s *Server) gateway(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		runID := r.Header.Get(RunHeader)
		if runID == "" {
			next.ServeHTTP(w, r)
			return
		}

		hst, ok := s.hostByBearer(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			apiError(w, http.StatusUnauthorized, codeInvalidToken, "invalid token")
			return
		}

		if !s.claimSession(w, r, hst) {
			return
		}

		s.mu.Lock()
		rn, ok := s.runs[runID]
		ended := ok && runEnded(rn.State)
		s.mu.Unlock()
		switch {
		case !ok || rn.hostID != hst.id:
			apiError(w, http.StatusNotFound, codeNotFound, "not found")
		case ended:
			apiError(w, http.StatusConflict, codeTaskState, "the run has ended")
		default:
			next.ServeHTTP(w, r)
		}
	})
}

func (s *Server) newHost() *host {
	c := s.newConnection("")
	h := &host{id: s.nextID("hst"), conn: c, folders: map[string]string{}, acked: map[int64]bool{},
		results: map[int64]Ack{}}
	c.host = h
	s.hosts = append(s.hosts, h)
	return h
}

func (s *Server) currentHost() *host {
	if len(s.hosts) == 0 {
		return nil
	}
	return s.hosts[len(s.hosts)-1]
}

func (s *Server) mustHost() *host {
	h := s.currentHost()
	if h == nil {
		panic("fakedesklet: no host is connected")
	}
	return h
}

func (s *Server) hostByID(id string) *host {
	for _, h := range s.hosts {
		if h.id == id {
			return h
		}
	}
	panic("fakedesklet: no host " + id)
}

func (s *Server) mustRun(id string) *run {
	r, ok := s.runs[id]
	if !ok {
		panic("fakedesklet: no run " + id)
	}
	return r
}

func (s *Server) endRequests(r *run, to string) {
	for i := range r.Requests {
		if r.Requests[i].State == RequestPending {
			r.Requests[i].State = to
		}
	}
}

func pendingRequest(r *run) int {
	return slices.IndexFunc(r.Requests, func(rq RunRequest) bool { return rq.State == RequestPending })
}

func runEnded(state string) bool {
	return state == RunFinished || state == RunFailed || state == RunCanceled || state == "lost"
}

func setIf(dst, v *string) {
	if v != nil {
		*dst = *v
	}
}

func isObject(raw json.RawMessage) bool {
	var m map[string]json.RawMessage
	return len(bytes.TrimSpace(raw)) > 0 && json.Unmarshal(raw, &m) == nil && m != nil
}

func runeLen(s string) int { return utf8.RuneCountInString(s) }

func nonNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func defaultFolder(list []HostFolder) HostFolder {
	for _, f := range list {
		if !f.Own {
			return f
		}
	}
	return list[0]
}
