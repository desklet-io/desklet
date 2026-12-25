package fakedesklet

import (
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/desklet-io/desklet/internal/hostapi"
)

const (
	maxGitVersion  = 64
	maxBranches    = 200
	maxBranchBytes = 255
	maxSetBytes    = 16 << 20
	maxStepError   = 500
	taskPrefix     = "desklet/"

	DeliveryWorking  = "working"
	DeliveryFailed   = "failed"
	DeliveryConflict = "conflict"
	DeliveryEnded    = "done"
)

var (
	shaRe       = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	steps       = []string{"commit", "merge", "push", "pr"}
	stepStates  = []string{"done", "failed", "conflict"}
	mergeKinds  = []string{"text", "binary", "deleted", "large"}
	mergeEOLs   = []string{"", "lf", "crlf", "mixed"}
	mergeSides  = []string{"base", "target", "source"}
	deleteState = []string{"deleted", "failed"}
)

type StepPost struct {
	Step        string   `json:"step"`
	State       string   `json:"state"`
	CommitSHA   string   `json:"commit_sha"`
	MergeSHA    string   `json:"merge_sha"`
	FastForward *bool    `json:"fast_forward"`
	PRURL       string   `json:"pr_url"`
	PRNumber    int      `json:"pr_number"`
	Set         string   `json:"set"`
	Error       string   `json:"error"`
	Files       []string `json:"files"`
}

type SourceDeletePost struct {
	Attempt int    `json:"attempt"`
	State   string `json:"state"`
	Error   string `json:"error"`
}

type PRPost struct {
	State  string `json:"state"`
	Checks struct {
		State  string   `json:"state"`
		Failed []string `json:"failed"`
	} `json:"checks"`
	Review   string `json:"review"`
	Reviewer string `json:"reviewer"`
	Conflict bool   `json:"conflict"`
	Comments []struct {
		Author string `json:"author"`
		Body   string `json:"body"`
	} `json:"comments"`
	Log string `json:"log"`
}

type DeliveryView struct {
	State         string
	Steps         []StepPost
	SourceDeletes []SourceDeletePost
	PRs           []PRPost
}

type MergeFile struct {
	N     int    `json:"n"`
	Path  string `json:"path"`
	Kind  string `json:"kind"`
	Mode  string `json:"mode"`
	EOL   string `json:"eol"`
	BOM   bool   `json:"bom"`
	Sizes struct {
		Base   *int64 `json:"base"`
		Target *int64 `json:"target"`
		Source *int64 `json:"source"`
	} `json:"sizes"`
}

type MergeTake struct {
	N    int    `json:"n"`
	Take string `json:"take"`
}

type MergeSetView struct {
	Owner      string
	TargetSHA  string
	SourceSHA  string
	Files      []MergeFile
	Blobs      map[string][]byte
	Complete   bool
	Resolution []MergeTake
	Results    map[int][]byte
}

type hostDelivery struct {
	hostID string
	last   string
	refuse string
	DeliveryView
}

// NewDelivery opens a delivery on the run's computer; its commands go out through SendDeliver and SendDeleteBranch.
// It ends once the action's last step is posted done.
func (s *Server) NewDelivery(runID, action string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	rn := s.mustRun(runID)
	id := s.nextID("dlv")
	last := map[string]string{"merge": "merge", "merge_push": "push", "pr": "pr"}[action]
	s.deliveries[id] = &hostDelivery{hostID: rn.hostID, last: last, DeliveryView: DeliveryView{State: DeliveryWorking}}
	return id
}

// SendDeliver sends the command again with every input, as Desklet's resend and retry do; a failed step waits again.
func (s *Server) SendDeliver(deliveryID, runID string, payload any) int64 {
	s.mu.Lock()
	if d := s.mustDelivery(deliveryID); d.State == DeliveryFailed || d.State == DeliveryConflict {
		d.State = DeliveryWorking
	}
	s.mu.Unlock()
	return s.sendDelivery(deliveryID, "deliver", runID, payload)
}

func (s *Server) SendDeleteBranch(deliveryID string, payload any) int64 {
	return s.sendDelivery(deliveryID, "delete_branch", "", payload)
}

func (s *Server) sendDelivery(deliveryID, kind, runID string, payload any) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hostByID(s.mustDelivery(deliveryID).hostID)
	s.enqueue(h, kind, runID, payload)
	return h.seq
}

// EndDelivery makes the delivery refuse later step posts with 409, as a canceled or finished one does.
func (s *Server) EndDelivery(deliveryID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mustDelivery(deliveryID).State = DeliveryEnded
}

// RefuseStep makes the delivery answer 400 to step posts in the state, as Desklet does to a post it cannot accept.
func (s *Server) RefuseStep(deliveryID, state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mustDelivery(deliveryID).refuse = state
}

func (s *Server) Delivery(deliveryID string) DeliveryView {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.mustDelivery(deliveryID).DeliveryView
	v.Steps, v.SourceDeletes, v.PRs = slices.Clone(v.Steps), slices.Clone(v.SourceDeletes), slices.Clone(v.PRs)
	return v
}

func (s *Server) MergeSet(setID string) MergeSetView {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.merges[setID]
	if m == nil {
		panic("fakedesklet: unknown merge set " + setID)
	}
	v := *m
	v.Files, v.Resolution = slices.Clone(v.Files), slices.Clone(v.Resolution)
	v.Blobs, v.Results = cloneBlobs(v.Blobs), cloneBlobs(v.Results)
	return v
}

// ResolveMerge saves the person's choice per file and the results they wrote, as the browser does.
func (s *Server) ResolveMerge(setID string, takes []MergeTake, results map[int][]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.merges[setID]
	m.Resolution, m.Results = slices.Clone(takes), cloneBlobs(results)
}

func (s *Server) mustDelivery(id string) *hostDelivery {
	d := s.deliveries[id]
	if d == nil {
		panic("fakedesklet: unknown delivery " + id)
	}
	return d
}

func (s *Server) deliveryStep(w http.ResponseWriter, r *http.Request, h *host) {
	var req StepPost
	if !decodeLimited(w, r, hostapi.MaxStepBody, &req) {
		return
	}
	if msg := validateStep(req); msg != "" {
		apiError(w, http.StatusBadRequest, codeValidation, msg)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.ownDelivery(w, r, h)
	if !ok {
		return
	}
	if req.State == d.refuse {
		apiError(w, http.StatusBadRequest, codeValidation, "the step cannot be accepted")
		return
	}
	if m := s.merges[req.Set]; req.Set != "" && (m == nil || m.Owner != r.PathValue("delivery") || !m.Complete) {
		apiError(w, http.StatusConflict, codeTaskState, "the conflict set is not this delivery's complete set")
		return
	}
	d.Steps = append(d.Steps, req)
	switch {
	case req.State != "done":
		d.State = req.State
	case req.Step == d.last:
		d.State = DeliveryEnded
	}
	writeJSON(w, http.StatusOK, struct {
		State string `json:"state"`
	}{d.State})
}

func validateStep(p StepPost) string {
	switch {
	case !slices.Contains(steps, p.Step):
		return "step: commit, merge, push or pr"
	case !slices.Contains(stepStates, p.State):
		return "state: done, failed or conflict"
	case (p.State == "failed") != (p.Error != ""), runeLen(p.Error) > maxStepError:
		return "error: required by failed and only there, at most 500"
	case (p.State == "conflict") != (p.Set != ""), p.State == "conflict" && p.Step != "merge":
		return "set: required by a merge conflict and only there"
	case len(p.Files) > hostapi.MaxMergeFiles:
		return "files: at most 50"
	case p.CommitSHA != "" && !shaRe.MatchString(p.CommitSHA), p.MergeSHA != "" && !shaRe.MatchString(p.MergeSHA):
		return "commit_sha and merge_sha: 40 or 64 hex characters"
	case p.PRURL != "" && (!strings.HasPrefix(p.PRURL, "https://") || len(p.PRURL) > 2048):
		return "pr_url: https://, at most 2048"
	}
	return ""
}

func (s *Server) sourceDelete(w http.ResponseWriter, r *http.Request, h *host) {
	var req SourceDeletePost
	if !decodeLimited(w, r, hostapi.MaxSourceDeleteBody, &req) {
		return
	}
	if req.Attempt < 1 || !slices.Contains(deleteState, req.State) || runeLen(req.Error) > maxStepError {
		apiError(w, http.StatusBadRequest, codeValidation, "attempt 1 or more, state deleted or failed")
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.deliveries[r.PathValue("delivery")]
	if d == nil || d.hostID != h.id {
		apiError(w, http.StatusNotFound, codeNotFound, "no such delivery")
		return
	}
	d.SourceDeletes = append(d.SourceDeletes, req)
	writeJSON(w, http.StatusOK, struct {
		State string `json:"state"`
	}{req.State})
}

var (
	prStates      = []string{"open", "merged", "closed"}
	prCheckStates = []string{"none", "pending", "success", "failure"}
	prReviews     = []string{"none", "review_required", "approved", "changes_requested"}
)

// pullRequest takes reports only for an ended pr delivery, as Desklet does
func (s *Server) pullRequest(w http.ResponseWriter, r *http.Request, h *host) {
	var req PRPost
	if !decodeLimited(w, r, hostapi.MaxPRBody, &req) {
		return
	}
	if !slices.Contains(prStates, req.State) || !slices.Contains(prCheckStates, req.Checks.State) ||
		!slices.Contains(prReviews, req.Review) || len(req.Comments) > 20 || len(req.Log) > 8<<10 {
		apiError(w, http.StatusBadRequest, codeValidation, "a pull request report")
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.deliveries[r.PathValue("delivery")]
	switch {
	case d == nil || d.hostID != h.id:
		apiError(w, http.StatusNotFound, codeNotFound, "no such delivery")
		return
	case d.State != DeliveryEnded:
		apiError(w, http.StatusConflict, codeTaskState, "the delivery is not in a state that allows this")
		return
	}
	d.PRs = append(d.PRs, req)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) ownDelivery(w http.ResponseWriter, r *http.Request, h *host) (*hostDelivery, bool) {
	d := s.deliveries[r.PathValue("delivery")]
	switch {
	case d == nil || d.hostID != h.id:
		apiError(w, http.StatusNotFound, codeNotFound, "no such delivery")
		return nil, false
	case d.State != DeliveryWorking:
		apiError(w, http.StatusConflict, codeTaskState, "the delivery is not in a state that allows this")
		return nil, false
	}
	return d, true
}

func (s *Server) createMerge(w http.ResponseWriter, r *http.Request, h *host) {
	var req struct {
		Owner     string      `json:"owner"`
		TargetSHA string      `json:"target_sha"`
		SourceSHA string      `json:"source_sha"`
		Files     []MergeFile `json:"files"`
	}
	if !decodeLimited(w, r, hostapi.MaxMergeBody, &req) {
		return
	}
	if msg := validateMerge(req.TargetSHA, req.SourceSHA, req.Files); msg != "" {
		apiError(w, http.StatusBadRequest, codeValidation, msg)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if d := s.deliveries[req.Owner]; d == nil || d.hostID != h.id {
		apiError(w, http.StatusNotFound, codeNotFound, "no such delivery")
		return
	}
	for id, m := range s.merges {
		if m.Owner == req.Owner && m.TargetSHA == req.TargetSHA && m.SourceSHA == req.SourceSHA {
			writeJSON(w, http.StatusOK, struct {
				Set string `json:"set"`
			}{id})
			return
		}
	}
	id := s.nextID("mrg")
	s.merges[id] = &MergeSetView{Owner: req.Owner, TargetSHA: req.TargetSHA, SourceSHA: req.SourceSHA,
		Files: req.Files, Blobs: map[string][]byte{}}
	writeJSON(w, http.StatusOK, struct {
		Set string `json:"set"`
	}{id})
}

func validateMerge(target, source string, files []MergeFile) string {
	switch {
	case !shaRe.MatchString(target) || !shaRe.MatchString(source):
		return "target_sha and source_sha: 40 or 64 hex characters"
	case len(files) == 0 || len(files) > hostapi.MaxMergeFiles:
		return "files: 1 to 50"
	}

	var total int64
	for i, f := range files {
		sizes := []*int64{f.Sizes.Base, f.Sizes.Target, f.Sizes.Source}
		switch {
		case f.N != i+1:
			return "files: n counts from 1"
		case f.Path == "" || len(f.Path) > maxPathBytes:
			return "files: a path of 1 to 1024 bytes"
		case !slices.Contains(mergeKinds, f.Kind), !slices.Contains(mergeEOLs, f.EOL):
			return "files: kind text, binary, deleted or large; eol lf, crlf or mixed"
		case f.Kind == "text" && (f.Sizes.Target == nil || f.Sizes.Source == nil):
			return "files: a text file needs the target and the source versions"
		case f.Kind == "deleted" && (f.Sizes.Target == nil) == (f.Sizes.Source == nil):
			return "files: a deleted file has exactly one of the target and the source versions"
		}
		for _, size := range sizes {
			if size != nil && f.Kind == "text" {
				if *size > hostapi.MaxMergeFile {
					return "files: a text version is at most 1 MiB"
				}
				total += *size
			}
		}
	}
	if total > maxSetBytes {
		return "files: the text versions add up to more than 16 MiB"
	}
	return ""
}

func (s *Server) putMergeFile(w http.ResponseWriter, r *http.Request, h *host) {
	side := r.PathValue("side")
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, hostapi.MaxMergeFile))
	if err != nil {
		apiError(w, http.StatusBadRequest, codeValidation, "a version is at most 1 MiB")
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	m, f, ok := s.mergeFile(w, r, h)
	if !ok {
		return
	}
	size := map[string]*int64{"base": f.Sizes.Base, "target": f.Sizes.Target, "source": f.Sizes.Source}[side]
	switch {
	case !slices.Contains(mergeSides, side) || f.Kind != "text" || size == nil:
		apiError(w, http.StatusBadRequest, codeValidation, "side: a version this text file has")
	case int64(len(data)) != *size:
		apiError(w, http.StatusBadRequest, codeValidation, "the version's size differs from the set's")
	case m.Complete:
		apiError(w, http.StatusConflict, codeTaskState, "the set is complete")
	default:
		m.Blobs[strconv.Itoa(f.N)+"/"+side] = data
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) completeMerge(w http.ResponseWriter, r *http.Request, h *host) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.ownMerge(w, r, h)
	if !ok {
		return
	}
	for _, f := range m.Files {
		sizes := map[string]*int64{"base": f.Sizes.Base, "target": f.Sizes.Target, "source": f.Sizes.Source}
		for _, side := range mergeSides {
			if _, stored := m.Blobs[strconv.Itoa(f.N)+"/"+side]; f.Kind == "text" && sizes[side] != nil && !stored {
				apiError(w, http.StatusConflict, codeTaskState, "a version is missing")
				return
			}
		}
	}
	m.Complete = true
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) mergeResolution(w http.ResponseWriter, r *http.Request, h *host) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.ownMerge(w, r, h)
	if !ok {
		return
	}
	if m.Resolution == nil {
		apiError(w, http.StatusConflict, codeTaskState, "the set is not resolved")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Files []MergeTake `json:"files"`
	}{m.Resolution})
}

func (s *Server) mergeResult(w http.ResponseWriter, r *http.Request, h *host) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, f, ok := s.mergeFile(w, r, h)
	if !ok {
		return
	}
	data, saved := m.Results[f.N]
	if !saved {
		apiError(w, http.StatusNotFound, codeNotFound, "no result for this file")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(data)
}

func (s *Server) ownMerge(w http.ResponseWriter, r *http.Request, h *host) (*MergeSetView, bool) {
	m := s.merges[r.PathValue("set")]
	if m == nil || s.deliveries[m.Owner] == nil || s.deliveries[m.Owner].hostID != h.id {
		apiError(w, http.StatusNotFound, codeNotFound, "no such set")
		return nil, false
	}
	return m, true
}

func (s *Server) mergeFile(w http.ResponseWriter, r *http.Request, h *host) (*MergeSetView, MergeFile, bool) {
	m, ok := s.ownMerge(w, r, h)
	if !ok {
		return nil, MergeFile{}, false
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 1 || n > len(m.Files) {
		apiError(w, http.StatusNotFound, codeNotFound, "no such file")
		return nil, MergeFile{}, false
	}
	return m, m.Files[n-1], true
}

func validBranches(names []string, head string) bool {
	if len(names) > maxBranches || head != "" && !slices.Contains(names, head) {
		return false
	}
	return !slices.ContainsFunc(names, func(n string) bool {
		return n == "" || len(n) > maxBranchBytes || strings.HasPrefix(n, taskPrefix) || strings.ContainsAny(n, " ~^:?*[\\")
	})
}

func validateRunGit(g RunGit) string {
	if !validBranches(g.Branches, g.Head) {
		return "git.branches: at most 200 valid names, head listed"
	}
	for name, sha := range g.Tips {
		if !slices.Contains(g.Branches, name) || !shaRe.MatchString(sha) {
			return "git.tips: listed branches to 40 or 64 hex characters"
		}
	}
	return ""
}

func cloneBlobs[K comparable](m map[K][]byte) map[K][]byte {
	if m == nil {
		return nil
	}
	out := make(map[K][]byte, len(m))
	for k, v := range m {
		out[k] = slices.Clone(v)
	}
	return out
}
