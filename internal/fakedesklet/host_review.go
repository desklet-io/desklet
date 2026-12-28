package fakedesklet

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/report"
)

const (
	maxAnswer      = 32 << 10
	maxRunFiles    = 5000
	maxSignals     = 50
	maxFlags       = 16
	maxSignalPaths = 20
	maxPathBytes   = 1024
)

var (
	signalKindRe = regexp.MustCompile(`^[a-z_]{1,32}$`)
	fileStatuses = []string{"added", "modified", "deleted", "renamed"}
)

type RunFile struct {
	Path         string   `json:"path"`
	Status       string   `json:"status"`
	OldPath      string   `json:"old_path"`
	LinesAdded   int      `json:"lines_added"`
	LinesRemoved int      `json:"lines_removed"`
	Binary       bool     `json:"binary"`
	Flags        []string `json:"flags"`
}

type RunSignal struct {
	Kind   string   `json:"kind"`
	Level  string   `json:"level"`
	Detail string   `json:"detail"`
	Paths  []string `json:"paths"`
}

type Ask struct {
	Run      string      `json:"run"`
	Task     AskTask     `json:"task"`
	About    AskAbout    `json:"about"`
	Resume   StartResume `json:"resume"`
	Question Remark      `json:"question"`
	Agent    AskAgent    `json:"agent"`
}

type AskTask struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	StartBranch string `json:"start_branch,omitempty"`
}

type AskAbout struct {
	Run     string `json:"run"`
	Attempt int    `json:"attempt"`
}

type AskAgent struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Folder   string         `json:"folder"`
	Runtime  string         `json:"runtime"`
	Options  map[string]any `json:"options"`
	WorkLog  string         `json:"workLog"`
	DeskOnly bool           `json:"desk_only,omitempty"`
}

// AddAsk queues a question about a finished work run as a new ask run, resuming that run's session like the server.
func (s *Server) AddAsk(about string, q Remark) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	ab := s.mustRun(about)
	if ab.State != RunFinished || ab.Ask {
		panic("fakedesklet: an ask needs a finished work run, not " + about)
	}

	if q.ID == "" {
		q.ID = s.nextID("rmk")
	}
	if q.From.Role == "" {
		q.From = From{Role: "owner", Name: "Owner"}
	}
	if q.Anchor == nil {
		q.Anchor = json.RawMessage(`{"type":"report","pointer":"/summary"}`)
	}

	st := ab.start
	a := Ask{
		Run:      s.nextID("run"),
		Task:     AskTask{ID: st.Task.ID, Title: st.Task.Title, StartBranch: st.Task.StartBranch},
		About:    AskAbout{Run: about, Attempt: st.Attempt},
		Resume:   StartResume{Session: ab.SessionID},
		Question: q,
		Agent: AskAgent{ID: st.Agent.ID, Name: st.Agent.Name, Folder: st.Agent.Folder, Runtime: st.Agent.Runtime,
			Options: st.Agent.Options, WorkLog: st.Agent.WorkLog, DeskOnly: st.Agent.DeskOnly},
	}

	s.runs[a.Run] = &run{id: a.Run, hostID: ab.hostID, workLog: st.Agent.WorkLog,
		RunView: RunView{State: RunStarting, Ask: true}}
	s.enqueue(s.hostByID(ab.hostID), "ask", a.Run, a)
	return a.Run
}

func (s *Server) SetReturned(task, comment string, remarks []Remark) {
	s.mu.Lock()
	defer s.mu.Unlock()
	remarks = append([]Remark{}, remarks...)
	for i := range remarks {
		if remarks[i].From.Role == "" {
			remarks[i].From = From{Role: "owner", Name: "Owner"}
		}
	}
	s.returned[task] = StartComment{Comment: comment, Remarks: remarks}
}

func (s *Server) ReportReject() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rejectReport = true
}

// RefuseReview makes the run's changes, patch and report posts answer 409, as a run the server already ended would.
func (s *Server) RefuseReview(runID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mustRun(runID).refused = true
}

func (s *Server) runChanges(w http.ResponseWriter, r *http.Request, h *host) {
	var req struct {
		BaseRevision string      `json:"base_revision"`
		Files        []RunFile   `json:"files"`
		FilesChanged *int        `json:"files_changed"`
		Signals      []RunSignal `json:"signals"`
		Git          *RunGit     `json:"git"`
	}
	body, ok := s.hostRunBody(w, r, h, hostapi.MaxChangesBody, &req)
	if !ok {
		return
	}
	msg := validateChanges(req.BaseRevision, req.Files, req.Signals)
	if msg == "" && req.Git != nil {
		msg = validateRunGit(*req.Git)
	}
	if msg != "" {
		apiError(w, http.StatusBadRequest, codeValidation, msg)
		return
	}
	filesChanged := len(req.Files)
	if req.FilesChanged != nil {
		if len(req.Files) > 0 || *req.FilesChanged < 0 {
			apiError(w, http.StatusBadRequest, codeValidation, "files_changed: only a count without files, 0 or more")
			return
		}
		filesChanged = *req.FilesChanged
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	rn := s.runs[r.PathValue("run")]
	rn.Posts = append(rn.Posts, Post{Route: "changes", Body: body})
	if !takesReview(rn) {
		apiError(w, http.StatusConflict, codeTaskState, "the run is not active")
		return
	}

	stored := !rn.changed
	if stored {
		rn.changed = true
		rn.Base, rn.Files, rn.FilesChanged, rn.Signals = req.BaseRevision, req.Files, filesChanged, req.Signals
		rn.Git = req.Git
	}
	writeJSON(w, http.StatusOK, struct {
		Stored bool `json:"stored"`
	}{stored})
}

func validateChanges(base string, files []RunFile, signals []RunSignal) string {
	switch {
	case runeLen(base) > 100:
		return "base_revision: at most 100 characters"
	case len(files) > maxRunFiles:
		return "files: at most 5000"
	case len(signals) > maxSignals:
		return "signals: at most 50"
	}

	for _, f := range files {
		switch {
		case f.Path == "" || len(f.Path) > maxPathBytes || len(f.OldPath) > maxPathBytes:
			return "files: a path of 1 to 1024 bytes"
		case !slices.Contains(fileStatuses, f.Status):
			return "files: status is added, modified, deleted or renamed"
		case f.LinesAdded < 0 || f.LinesRemoved < 0:
			return "files: lines are not negative"
		case len(f.Flags) > maxFlags || slices.ContainsFunc(f.Flags, func(k string) bool { return !signalKindRe.MatchString(k) }):
			return "files: at most 16 flags of [a-z_]{1,32}"
		}
	}

	for _, sg := range signals {
		switch {
		case !signalKindRe.MatchString(sg.Kind):
			return "signals: kind must match [a-z_]{1,32}"
		case sg.Level != "" && sg.Level != "careful" && sg.Level != "deep":
			return "signals: level is careful or deep"
		case runeLen(sg.Detail) > 500:
			return "signals: detail at most 500 characters"
		case len(sg.Paths) > maxSignalPaths || slices.ContainsFunc(sg.Paths, func(p string) bool { return len(p) > maxPathBytes }):
			return "signals: at most 20 paths of 1024 bytes"
		}
	}
	return ""
}

func (s *Server) runPatch(w http.ResponseWriter, r *http.Request, h *host) {
	if !s.ownRun(w, r, h) {
		return
	}

	patch, err := io.ReadAll(http.MaxBytesReader(w, r.Body, hostapi.MaxPatchBody))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		apiError(w, http.StatusBadRequest, codeDecode, "patch: at most 8 MiB")
		return
	case err != nil:
		apiError(w, http.StatusBadRequest, codeDecode, "patch: cannot read the body")
		return
	case len(patch) == 0:
		apiError(w, http.StatusBadRequest, codeValidation, "patch: empty")
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	rn := s.runs[r.PathValue("run")]
	rn.Posts = append(rn.Posts, Post{Route: "patch"})
	switch {
	case !takesReview(rn):
		apiError(w, http.StatusConflict, codeTaskState, "the run is not active")
	case rn.Patch != nil && len(rn.Patch) != len(patch):
		apiError(w, http.StatusConflict, codeTaskState, "the run already has another patch")
	default:
		if rn.Patch == nil {
			rn.Patch = patch
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) runReport(w http.ResponseWriter, r *http.Request, h *host) {
	var req struct {
		Schema  int    `json:"schema"`
		Asked   string `json:"asked"`
		Summary string `json:"summary"`
		Outcome string `json:"outcome"`
	}
	body, ok := s.hostRunBody(w, r, h, report.MaxBytes, &req)
	if !ok {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if msg := validateReport(req.Schema, req.Asked, req.Summary, req.Outcome); msg != "" || s.rejectReport {
		s.rejectReport = false
		apiError(w, http.StatusBadRequest, codeValidation, cmp.Or(msg, "report: rejected"))
		return
	}

	rn := s.runs[r.PathValue("run")]
	rn.Posts = append(rn.Posts, Post{Route: "report", Body: body})
	if !takesReview(rn) {
		apiError(w, http.StatusConflict, codeTaskState, "the run is not active")
		return
	}

	if rn.ReportID == "" {
		rn.ReportID, rn.Report = s.nextID("itm"), body
	}
	writeJSON(w, http.StatusOK, struct {
		Report string `json:"report"`
	}{rn.ReportID})
}

func validateReport(schema int, asked, summary, outcome string) string {
	switch {
	case schema != 1:
		return "schema: must be 1"
	case runeLen(asked) < 1 || runeLen(asked) > 4000:
		return "asked: 1 to 4000 characters"
	case runeLen(summary) < 1 || runeLen(summary) > 4000:
		return "summary: 1 to 4000 characters"
	case outcome != "done" && outcome != "partial" && outcome != "blocked":
		return "outcome: done, partial or blocked"
	}
	return ""
}

func validateAnswer(state, answer string) string {
	answer = strings.TrimSpace(answer)
	switch {
	case state != RunFinished:
		return "answer: only when a run finishes"
	case answer == "" || len(answer) > maxAnswer:
		return "answer: 1 to 32768 bytes"
	case !utf8.ValidString(answer) || strings.ContainsRune(answer, 0):
		return "answer: valid UTF-8 with no NUL"
	}
	return ""
}

func (s *Server) ownRun(w http.ResponseWriter, r *http.Request, h *host) bool {
	s.mu.Lock()
	rn, ok := s.runs[r.PathValue("run")]
	ok = ok && rn.hostID == h.id
	s.mu.Unlock()
	if !ok {
		apiError(w, http.StatusNotFound, codeNotFound, "not found")
	}
	return ok
}

func takesReview(rn *run) bool {
	return !runEnded(rn.State) && !rn.Ask && !rn.refused
}
