package fakedesklet

import (
	"net/http"
	"slices"

	"github.com/desklet-io/desklet/internal/hostapi"
)

const (
	CopyApplying   = "applying"
	CopyDiscarding = "discarding"
	CopyApplied    = "applied"
	CopyDiscarded  = "discarded"
	CopyConflict   = "conflict"
	CopyFailed     = "failed"

	maxCopyFiles = 50
	maxCopyError = 500
)

type CopyView struct {
	State    string   `json:"state"`
	Files    []string `json:"files"`
	Error    string   `json:"error"`
	Staged   bool     `json:"staged"`
	Unstaged []string `json:"unstaged"`
}

// ApplyCopy answers the run's copy question with Apply, as the owner would.
func (s *Server) ApplyCopy(runID string) int64 {
	return s.copyCommand(runID, "apply", CopyApplying)
}

func (s *Server) DiscardCopy(runID string) int64 {
	return s.copyCommand(runID, "discard", CopyDiscarding)
}

func (s *Server) copyCommand(runID, kind, state string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	rn := s.mustRun(runID)
	rn.Copy = CopyView{State: state}

	h := s.hostByID(rn.hostID)
	s.enqueue(h, kind, runID, struct {
		Run    string `json:"run"`
		Task   string `json:"task"`
		Folder string `json:"folder"`
	}{runID, rn.start.Task.ID, rn.start.Agent.Folder})
	return h.seq
}

func (s *Server) runCopy(w http.ResponseWriter, r *http.Request, h *host) {
	var req CopyView
	raw, ok := s.hostRunBody(w, r, h, hostapi.MaxCopyBody, &req)
	if !ok {
		return
	}
	if msg := validateCopy(req); msg != "" {
		apiError(w, http.StatusBadRequest, codeValidation, msg)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	rn := s.runs[r.PathValue("run")]
	rn.Posts = append(rn.Posts, Post{Route: "copy", Body: raw})
	if rn.Copy.State == req.State {
		writeJSON(w, http.StatusOK, struct {
			State string `json:"state"`
		}{rn.Copy.State})
		return
	}
	if !copyMoves(rn.Copy.State, req.State) {
		apiError(w, http.StatusConflict, codeTaskState, "the copy is not waiting for this result")
		return
	}

	rn.Copy = req
	writeJSON(w, http.StatusOK, struct {
		State string `json:"state"`
	}{req.State})
}

func validateCopy(c CopyView) string {
	switch {
	case !slices.Contains([]string{CopyApplied, CopyDiscarded, CopyConflict, CopyFailed}, c.State):
		return "state: applied, discarded, conflict or failed"
	case c.State != CopyConflict && len(c.Files) > 0, len(c.Files) > maxCopyFiles:
		return "files: only on conflict, at most 50"
	case c.State != CopyApplied && (c.Staged || len(c.Unstaged) > 0), len(c.Unstaged) > maxCopyFiles:
		return "staged, unstaged: only on applied, at most 50"
	case slices.ContainsFunc(slices.Concat(c.Files, c.Unstaged), func(f string) bool { return f == "" || len(f) > maxPathBytes }):
		return "files, unstaged: 1 to 1024 bytes each"
	case (c.State == CopyFailed) != (c.Error != ""), runeLen(c.Error) > maxCopyError:
		return "error: required by failed and only there, at most 500"
	}
	return ""
}

func copyMoves(from, to string) bool {
	switch from {
	case CopyApplying:
		return to == CopyApplied || to == CopyConflict || to == CopyFailed
	case CopyDiscarding:
		return to == CopyDiscarded || to == CopyFailed
	}
	return false
}
