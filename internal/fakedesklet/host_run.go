package fakedesklet

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/desklet-io/desklet/internal/hostapi"
)

func (s *Server) runState(w http.ResponseWriter, r *http.Request, h *host) {
	var req struct {
		State     string          `json:"state"`
		Error     *string         `json:"error"`
		SessionID *string         `json:"runtime_session_id"`
		Branch    *string         `json:"branch"`
		Status    *string         `json:"status_text"`
		Usage     json.RawMessage `json:"usage"`
		Answer    *string         `json:"answer"`
		ErrorKind string          `json:"error_kind"`
		Resumed   *bool           `json:"resumed"`
		ResetAt   *time.Time      `json:"limit_reset_at"`
	}
	body, ok := s.hostRunBody(w, r, h, hostapi.MaxRunStateBody, &req)
	if !ok {
		return
	}
	if msg := validateRunState(req.State, req.Error, req.SessionID, req.Branch, req.Usage); msg != "" {
		apiError(w, http.StatusBadRequest, codeValidation, msg)
		return
	}
	if msg := validateRecovery(req.State, req.ErrorKind, req.Resumed, req.ResetAt); msg != "" {
		apiError(w, http.StatusBadRequest, codeValidation, msg)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	rn := s.runs[r.PathValue("run")]
	if req.Answer != nil {
		if msg := validateAnswer(req.State, *req.Answer); msg != "" {
			apiError(w, http.StatusBadRequest, codeValidation, msg)
			return
		}
	}
	rn.Posts = append(rn.Posts, Post{Route: "state", Body: body})
	if runEnded(rn.State) {
		writeRunState(w, rn.State)
		return
	}

	setIf(&rn.Error, req.Error)
	setIf(&rn.SessionID, req.SessionID)
	setIf(&rn.Branch, req.Branch)
	setIf(&rn.StatusText, req.Status)
	if req.ErrorKind != "" {
		rn.ErrorKind = req.ErrorKind
	}
	if req.Resumed != nil {
		rn.Resumed = req.Resumed
	}
	if req.ResetAt != nil {
		rn.LimitResetAt = *req.ResetAt
	}
	if req.Answer != nil {
		rn.Answer = strings.TrimSpace(*req.Answer)
	}
	if len(req.Usage) > 0 && string(req.Usage) != "null" {
		rn.Usage = req.Usage
	}

	switch {
	case req.State == RunFinished && rn.State == RunWaiting && pendingRequest(rn) < 0:
	case req.State == RunRunning:
		if rn.State == RunStarting {
			rn.State = RunRunning
		}
	default:
		rn.State = req.State
		s.endRequests(rn, RequestExpired)
	}
	writeRunState(w, rn.State)
}

func validateRunState(state string, errText, session, branch *string, usage json.RawMessage) string {
	switch {
	case !slices.Contains([]string{RunRunning, RunFinished, RunFailed}, state):
		return "state: must be running, finished or failed"
	case state == RunFailed && (errText == nil || *errText == ""):
		return "error: say why the run failed"
	case state != RunFailed && errText != nil && *errText != "":
		return "error: only a failed run has an error"
	case errText != nil && runeLen(*errText) > 2000:
		return "error: at most 2000 characters"
	case session != nil && runeLen(*session) > 200:
		return "runtime_session_id: at most 200 characters"
	case branch != nil && runeLen(*branch) > 255:
		return "branch: at most 255 characters"
	case len(usage) > 0 && string(usage) != "null" && (len(usage) > maxUsage || !isObject(usage)):
		return "usage: must be an object of at most 4096 bytes"
	}
	return ""
}

func validateRecovery(state, kind string, resumed *bool, resetAt *time.Time) string {
	switch {
	case resetAt != nil && kind != "usage_limit":
		return "limit_reset_at: only with usage_limit"
	case resumed != nil && state != RunRunning:
		return "resumed: only a running run reports it"
	case kind != "" && (state != RunFailed || !slices.Contains([]string{"interrupted", "usage_limit"}, kind)):
		return "error_kind: must be interrupted or usage_limit, on a failed run"
	}
	return ""
}

func writeRunState(w http.ResponseWriter, state string) {
	writeJSON(w, http.StatusOK, struct {
		State string `json:"state"`
	}{state})
}

func (s *Server) runEvents(w http.ResponseWriter, r *http.Request, h *host) {
	var req struct {
		Events []struct {
			Seq     int             `json:"seq"`
			Kind    string          `json:"kind"`
			Payload json.RawMessage `json:"payload"`
			At      string          `json:"at"`
		} `json:"events"`
	}
	body, ok := s.hostRunBody(w, r, h, hostapi.MaxEventsBody, &req)
	if !ok {
		return
	}
	if len(req.Events) < 1 || len(req.Events) > hostapi.MaxEvents {
		apiError(w, http.StatusBadRequest, codeValidation, "events: 1 to 200")
		return
	}

	events := make([]RunEvent, 0, len(req.Events))
	for _, e := range req.Events {
		at, err := time.Parse(time.RFC3339Nano, e.At)
		if e.Seq < 1 || err != nil || !isObject(e.Payload) {
			apiError(w, http.StatusBadRequest, codeValidation, "events: seq > 0, at and an object payload are required")
			return
		}
		events = append(events, RunEvent{Seq: e.Seq, Kind: e.Kind, Payload: e.Payload, At: at})
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	rn := s.runs[r.PathValue("run")]
	rn.Posts = append(rn.Posts, Post{Route: "events", Body: body})

	var res struct {
		Stored  int  `json:"stored"`
		Dropped int  `json:"dropped"`
		Capped  bool `json:"capped"`
	}
	for _, e := range events {
		switch {
		case rn.workLog != "full" || !slices.Contains(eventKinds, e.Kind):
			res.Dropped++
		case slices.ContainsFunc(rn.Events, func(old RunEvent) bool { return old.Seq == e.Seq }):
		default:
			rn.Events = append(rn.Events, e)
			res.Stored++
		}
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) runRequest(w http.ResponseWriter, r *http.Request, h *host) {
	var req struct {
		Ref   string          `json:"ref"`
		Kind  string          `json:"kind"`
		Title string          `json:"title"`
		Body  json.RawMessage `json:"body"`
	}
	body, ok := s.hostRunBody(w, r, h, hostapi.MaxRequestBody, &req)
	if !ok {
		return
	}
	if msg := validateRequest(req.Ref, req.Kind, req.Title, req.Body); msg != "" {
		apiError(w, http.StatusBadRequest, codeValidation, msg)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	rn := s.runs[r.PathValue("run")]
	rn.Posts = append(rn.Posts, Post{Route: "requests", Body: body})

	if i := slices.IndexFunc(rn.Requests, func(rq RunRequest) bool { return rq.Ref == req.Ref }); i >= 0 {
		writeRequest(w, rn.Requests[i])
		return
	}
	if rn.State != RunRunning && rn.State != RunWaiting || rn.Ask || pendingRequest(rn) >= 0 {
		apiError(w, http.StatusConflict, codeTaskState, "the run cannot take a request now")
		return
	}

	rq := RunRequest{
		ID: s.nextID("req"), Ref: req.Ref, Kind: req.Kind, Title: req.Title, Body: req.Body, State: RequestPending,
	}
	rn.Requests = append(rn.Requests, rq)
	writeRequest(w, rq)
}

func (s *Server) withdrawRequest(w http.ResponseWriter, r *http.Request, h *host) {
	if !s.ownRun(w, r, h) {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	rn := s.runs[r.PathValue("run")]
	rn.Posts = append(rn.Posts, Post{Route: "withdraw", Body: json.RawMessage(strconv.Quote(r.PathValue("ref")))})

	i := slices.IndexFunc(rn.Requests, func(rq RunRequest) bool { return rq.Ref == r.PathValue("ref") })
	if i < 0 {
		apiError(w, http.StatusNotFound, codeNotFound, "no such request")
		return
	}
	rq := &rn.Requests[i]
	if rq.State == RequestPending {
		rq.State = RequestWithdrawn
		if rn.State == RunWaiting {
			rn.State = RunRunning
		}
	}
	writeRequest(w, *rq)
}

func validateRequest(ref, kind, title string, body json.RawMessage) string {
	var b struct {
		Options []struct {
			ID    string `json:"id"`
			Label string `json:"label"`
			Kind  string `json:"kind"`
		} `json:"options"`
	}
	switch {
	case runeLen(ref) < 1 || runeLen(ref) > 64:
		return "ref: 1 to 64 characters"
	case kind != "permission" && kind != "question":
		return "kind: permission or question"
	case runeLen(title) < 1 || runeLen(title) > 200:
		return "title: 1 to 200 characters"
	case len(body) > maxPayload || !isObject(body) || json.Unmarshal(body, &b) != nil:
		return "body: an object of at most 16 KiB"
	case len(b.Options) > 6 || kind == "permission" && len(b.Options) == 0:
		return "options: 1 to 6 for a permission, at most 6 otherwise"
	}

	for _, o := range b.Options {
		if runeLen(o.ID) < 1 || runeLen(o.ID) > 64 || runeLen(o.Label) < 1 || runeLen(o.Label) > 120 ||
			!slices.Contains(optionKinds, o.Kind) {
			return "options: a bad id, label or kind"
		}
	}
	return ""
}

func writeRequest(w http.ResponseWriter, rq RunRequest) {
	writeJSON(w, http.StatusOK, struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}{rq.ID, rq.State})
}

func (s *Server) hostRunBody(w http.ResponseWriter, r *http.Request, h *host, limit int64, dst any) (
	json.RawMessage, bool) {
	if !s.ownRun(w, r, h) {
		return nil, false
	}

	var raw json.RawMessage
	if !decodeLimited(w, r, limit, &raw) {
		return nil, false
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		apiError(w, http.StatusBadRequest, codeDecode, "invalid json")
		return nil, false
	}
	return raw, true
}

func decodeLimited(w http.ResponseWriter, r *http.Request, limit int64, dst any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(dst); err != nil {
		apiError(w, http.StatusBadRequest, codeDecode, "invalid json")
		return false
	}
	return true
}
