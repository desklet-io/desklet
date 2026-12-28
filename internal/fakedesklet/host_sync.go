package fakedesklet

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/desklet-io/desklet/internal/hostapi"
)

func (s *Server) putState(w http.ResponseWriter, r *http.Request, h *host) {
	var st HostState
	if !decodeLimited(w, r, hostapi.MaxStateBody, &st) {
		return
	}
	msg := validateState(st)
	if msg == "" && !slices.Contains([]string{"", "missing", "signed_out", "ready"}, st.GH) {
		msg = "gh: missing, signed_out or ready"
	}
	if msg != "" {
		apiError(w, http.StatusBadRequest, codeValidation, msg)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	h.state = &st
	h.reports++
	folders := make([]FolderRef, 0, len(st.Folders))
	for _, f := range st.Folders {
		if h.folders[f.Path] == "" {
			h.folders[f.Path] = s.nextID("fld")
		}
		folders = append(folders, FolderRef{ID: h.folders[f.Path], Path: f.Path})
	}

	type hostRef struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	type serverRef struct {
		Version  string   `json:"version"`
		Protocol int      `json:"protocol"`
		Features []string `json:"features"`
	}
	writeJSON(w, http.StatusOK, struct {
		Host    hostRef     `json:"host"`
		Folders []FolderRef `json:"folders"`
		Server  serverRef   `json:"server"`
	}{hostRef{h.id, st.Name}, folders,
		serverRef{Version: "fake", Protocol: 1, Features: []string{"head", "results", "withdraw", "session",
			"delivery_limit", "pull_requests", "folder_question"}}})
}

func validateState(st HostState) string {
	switch {
	case runeLen(st.Name) < 1 || runeLen(st.Name) > 64:
		return "name: 1 to 64 characters"
	case runeLen(st.OSVersion) > 64 || runeLen(st.AppVersion) > 64:
		return "os_version and app_version: at most 64 characters"
	case !slices.Contains([]string{"macos", "linux", "windows"}, st.Platform):
		return "platform: macos, linux or windows"
	case !slices.Contains([]string{"seatbelt", "bwrap", "none"}, st.Protection):
		return "protection: seatbelt, bwrap or none"
	case !slices.Contains([]string{"", "model", "registries", "open"}, st.Network):
		return "network: model, registries or open"
	case st.MaxRuns < 1 || st.MaxRuns > 20:
		return "max_runs: 1 to 20"
	case len(st.Runtimes) > 20:
		return "runtimes: at most 20"
	case len(st.Folders) > 50:
		return "folders: at most 50"
	case st.Git != nil && runeLen(st.Git.Version) > maxGitVersion:
		return "git.version: at most 64 characters"
	}

	ids := map[string]bool{}
	for _, rt := range st.Runtimes {
		if !runtimeIDRe.MatchString(rt.ID) || runeLen(rt.Name) > 64 || runeLen(rt.Version) > 64 || ids[rt.ID] {
			return "runtimes: a bad or repeated id, name or version"
		}
		if !slices.Contains([]string{"", "none", st.Protection}, rt.Protection) {
			return "runtimes: protection is the computer's or none"
		}
		if !validPayments(rt.Payments) {
			return "runtimes: at most 2 payments, chatgpt or key, each once"
		}
		ids[rt.ID] = true
	}

	return validateFolders(st.Folders)
}

func validPayments(list []HostPayment) bool {
	kinds := map[string]bool{}
	for _, p := range list {
		if !slices.Contains([]string{"chatgpt", "key"}, p.Kind) || kinds[p.Kind] {
			return false
		}
		kinds[p.Kind] = true
	}
	return len(list) <= 2
}

func validateFolders(list []HostFolder) string {
	seen := map[string]bool{}
	for _, f := range list {
		if f.Path == "" || len(f.Path) > 1024 || !utf8.ValidString(f.Path) || seen[f.Path] {
			return "folders: paths are 1 to 1024 bytes and unique"
		}
		if runeLen(f.Label) < 1 || runeLen(f.Label) > 64 {
			return "folders: label 1 to 64 characters"
		}
		if !slices.Contains([]string{"none", "merge", "push", "pr"}, f.Deliver) {
			return "folders: deliver must be none, merge, push or pr"
		}
		if f.Branches != nil && (!f.Worktrees || !validBranches(f.Branches.Names, f.Branches.Head)) {
			return "folders: branches only on a copy folder, at most 200 valid names, head listed"
		}
		seen[f.Path] = true
	}
	return ""
}

func (s *Server) sync(w http.ResponseWriter, r *http.Request, h *host) {
	cursor, err := strconv.ParseInt(r.URL.Query().Get("cursor"), 10, 64)
	if r.URL.Query().Get("cursor") == "" {
		cursor, err = 0, nil
	}
	wait, werr := strconv.Atoi(r.URL.Query().Get("wait"))
	if r.URL.Query().Get("wait") == "" {
		wait, werr = 0, nil
	}
	if err != nil || cursor < 0 || werr != nil || wait < 0 || wait > hostapi.MaxSyncWait {
		apiError(w, http.StatusBadRequest, codeValidation, "cursor or wait is invalid")
		return
	}

	deadline := time.NewTimer(time.Duration(wait) * time.Second)
	defer deadline.Stop()
	for {
		s.mu.Lock()
		revoked, wake := h.conn.revoked, s.wake
		cmds, head := pendingCommands(h, cursor), h.seq
		old := s.oldHost(r)
		s.mu.Unlock()

		if revoked {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			apiError(w, http.StatusUnauthorized, codeInvalidToken, "invalid token")
			return
		}
		if old {
			s.refuseOldHost(w)
			return
		}
		if len(cmds) > 0 || wait == 0 {
			writeSync(w, cmds, cursor, head)
			return
		}

		select {
		case <-wake:
		case <-deadline.C:
			wait = 0
		case <-r.Context().Done():
			return
		}
	}
}

func pendingCommands(h *host, cursor int64) []Command {
	cmds := []Command{}
	for _, c := range h.commands {
		if c.Seq > cursor && !h.acked[c.Seq] && len(cmds) < hostapi.MaxSyncCommands {
			cmds = append(cmds, c)
		}
	}
	return cmds
}

func writeSync(w http.ResponseWriter, cmds []Command, cursor, head int64) {
	if len(cmds) > 0 {
		cursor = cmds[len(cmds)-1].Seq
	}
	writeJSON(w, http.StatusOK, struct {
		Commands []Command `json:"commands"`
		Cursor   int64     `json:"cursor"`
		Head     int64     `json:"head"`
	}{cmds, cursor, head})
}

func (s *Server) ack(w http.ResponseWriter, r *http.Request, h *host) {
	var req struct {
		Acks []Ack `json:"acks"`
	}
	if !decodeLimited(w, r, hostapi.MaxAckBody, &req) {
		return
	}
	if len(req.Acks) > hostapi.MaxAcks {
		apiError(w, http.StatusBadRequest, codeValidation, "acks: at most 100")
		return
	}
	for _, a := range req.Acks {
		if !slices.Contains(ackResults, a.Result) {
			apiError(w, http.StatusBadRequest, codeValidation, "every ack needs a result: applied, dropped or unsupported")
			return
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range req.Acks {
		if !h.acked[a.Seq] {
			h.acked[a.Seq] = true
			h.results[a.Seq] = a
		}
		h.acks = append(h.acks, a.Seq)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) enqueue(h *host, kind, runID string, payload any) {
	b, err := json.Marshal(payload)
	if err != nil {
		panic(fmt.Sprintf("fakedesklet: %s payload: %v", kind, err))
	}
	h.seq++
	h.commands = append(h.commands, Command{
		Seq: h.seq, Kind: kind, Run: runID, Payload: b, CreatedAt: time.Now().UTC().Truncate(time.Millisecond),
	})
	s.notify()
}

func (s *Server) notify() {
	close(s.wake)
	s.wake = make(chan struct{})
}
