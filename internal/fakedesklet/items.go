package fakedesklet

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type Item struct {
	ID           string     `json:"id"`
	DeskID       string     `json:"deskId"`
	Kind         string     `json:"kind"`
	Title        string     `json:"title"`
	Body         string     `json:"body"`
	URL          *string    `json:"url"`
	File         *File      `json:"file"`
	Pinned       bool       `json:"pinned"`
	Color        string     `json:"color"`
	Author       Author     `json:"author"`
	EditedBy     *Author    `json:"editedBy"`
	EditedAt     *time.Time `json:"editedAt"`
	VersionOf    *string    `json:"versionOf"`
	Version      int        `json:"version"`
	UploadStatus string     `json:"uploadStatus"`
	DoneAt       *time.Time `json:"doneAt"`
	InReplyTo    *string    `json:"inReplyTo"`
	CreatedAt    time.Time  `json:"createdAt"`
	UpdatedAt    time.Time  `json:"updatedAt"`

	Summary string `json:"-"`
	Blob    []byte `json:"-"`
}

func (s *Server) AddDesk(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC().Truncate(time.Second)
	d := Desk{ID: s.nextID("dsk"), Name: name, Position: len(s.desks), CreatedAt: now, UpdatedAt: now}
	s.desks = append(s.desks, d)
	return d.ID
}

// AddItem fills empty fields; a Blob defaults the kind to file and File to its size.
func (s *Server) AddItem(it Item) Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	it.ID = s.nextID("itm")
	if it.DeskID == "" {
		it.DeskID = InboxID
	}
	if it.Kind == "" && it.Blob != nil {
		it.Kind = "file"
	}
	if it.Kind == "" {
		it.Kind = "note"
	}
	if it.Blob != nil && it.File == nil {
		it.File = &File{Size: int64(len(it.Blob)), MIME: "application/octet-stream"}
	}
	if it.Author.Name == "" {
		it.Author = Author{Type: "device", ID: ptr("dev_1"), Name: "Chrome on macOS"}
	}
	if it.Version == 0 {
		it.Version = 1
	}
	if it.UploadStatus == "" {
		it.UploadStatus = "ready"
	}
	if it.CreatedAt.IsZero() {
		it.CreatedAt = time.Now().UTC()
	}
	if it.UpdatedAt.IsZero() {
		it.UpdatedAt = it.CreatedAt
	}
	s.items = append(s.items, it)
	return it
}

func (s *Server) Item(id string) (Item, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.itemIndex(id)
	if i < 0 {
		return Item{}, false
	}
	return s.items[i], true
}

func (s *Server) listDesks(w http.ResponseWriter, _ *http.Request, c *connection) {
	s.mu.Lock()
	defer s.mu.Unlock()
	desks := slices.Clone(s.desks)
	for i := range desks {
		if !desks[i].Inbox {
			continue
		}
		open := 0
		for _, it := range s.items {
			if it.DeskID == desks[i].ID && it.DoneAt == nil && it.UploadStatus == "ready" {
				open++
			}
		}
		desks[i].OpenCount = &open
	}
	writeJSON(w, http.StatusOK, struct {
		Mode  string `json:"mode"`
		Desks []Desk `json:"desks"`
	}{c.mode, desks})
}

func (s *Server) listItems(w http.ResponseWriter, r *http.Request, _ *connection) {
	q := r.URL.Query()
	var since time.Time
	if v := q.Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			apiError(w, http.StatusBadRequest, codeValidation, "since: RFC3339 timestamp")
			return
		}
		since = t
	}
	kind := q.Get("kind")
	if kind != "" && !slices.Contains([]string{"note", "link", "image", "file"}, kind) {
		apiError(w, http.StatusBadRequest, codeValidation, "kind: unknown value")
		return
	}
	done := q.Get("done")
	if done != "" && done != "only" && done != "include" {
		apiError(w, http.StatusBadRequest, codeValidation, "done: unknown value")
		return
	}
	limit, ok := parseLimit(q.Get("limit"))
	if !ok {
		apiError(w, http.StatusBadRequest, codeValidation, "limit: out of range")
		return
	}
	offset, ok := decodeCursor(q.Get("cursor"))
	if !ok {
		apiError(w, http.StatusBadRequest, codeValidation, "cursor: invalid")
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	deskID := r.PathValue("id")
	if !slices.ContainsFunc(s.desks, func(d Desk) bool { return d.ID == deskID }) {
		apiError(w, http.StatusNotFound, codeNotFound, "not found")
		return
	}
	var matched []Item
	for i := len(s.items) - 1; i >= 0; i-- {
		it := s.items[i]
		switch {
		case it.DeskID != deskID, it.UploadStatus != "ready", kind != "" && it.Kind != kind,
			!since.IsZero() && !it.UpdatedAt.After(since),
			done == "" && it.DoneAt != nil, done == "only" && it.DoneAt == nil:
			continue
		}
		matched = append(matched, it)
	}
	page := struct {
		Items      []Item  `json:"items"`
		NextCursor *string `json:"nextCursor"`
	}{Items: []Item{}}
	if offset < len(matched) {
		end := min(offset+limit, len(matched))
		page.Items = matched[offset:end]
		if end < len(matched) {
			page.NextCursor = ptr(encodeCursor(end))
		}
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) getItem(w http.ResponseWriter, r *http.Request, _ *connection) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.items, func(it Item) bool { return it.ID == r.PathValue("id") })
	if i < 0 {
		apiError(w, http.StatusNotFound, codeNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, s.items[i])
}

func (s *Server) download(w http.ResponseWriter, r *http.Request, _ *connection) {
	if v := r.URL.Query().Get("variant"); v != "" && v != "blob" && v != "thumb" {
		apiError(w, http.StatusBadRequest, codeValidation, "variant: unknown value")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.items, func(it Item) bool { return it.ID == r.PathValue("id") })
	switch {
	case i < 0, s.items[i].File == nil, r.URL.Query().Get("variant") == "thumb":
		apiError(w, http.StatusNotFound, codeNotFound, "not found")
		return
	case s.items[i].UploadStatus != "ready":
		apiError(w, http.StatusConflict, codeConflict, "the upload is not complete")
		return
	}
	sig := randomHex()
	s.signatures[sig] = s.items[i].ID
	q := url.Values{"X-Amz-Algorithm": {"AWS4-HMAC-SHA256"}, "X-Amz-Expires": {"600"}, "X-Amz-Signature": {sig}}
	w.Header().Set("Location", s.s3.URL+"/bucket/blobs/"+s.items[i].ID+"?"+q.Encode())
	w.WriteHeader(http.StatusFound)
}

func (s *Server) search(w http.ResponseWriter, r *http.Request, _ *connection) {
	q := r.URL.Query()
	terms := searchTerms(q.Get("q"))
	if len(terms) == 0 {
		apiError(w, http.StatusBadRequest, codeValidation, "q: no search terms")
		return
	}
	kind := q.Get("kind")
	if kind != "" && !slices.Contains([]string{"note", "link", "image", "file"}, kind) {
		apiError(w, http.StatusBadRequest, codeValidation, "kind: unknown value")
		return
	}
	limit := searchLimit
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			apiError(w, http.StatusBadRequest, codeValidation, "limit: out of range")
			return
		}
		limit = min(n, maxSearchLimit)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	desks := q["desk"]
	for _, d := range desks {
		if !slices.ContainsFunc(s.desks, func(x Desk) bool { return x.ID == d }) {
			apiError(w, http.StatusNotFound, codeNotFound, "not found")
			return
		}
	}
	out := struct {
		Items []Item `json:"items"`
	}{Items: []Item{}}
	for i := len(s.items) - 1; i >= 0 && len(out.Items) < limit; i-- {
		it := s.items[i]
		switch {
		case it.UploadStatus != "ready", kind != "" && it.Kind != kind, len(desks) > 0 && !slices.Contains(desks, it.DeskID):
			continue
		}
		if matchesTerms(it, terms) {
			out.Items = append(out.Items, it)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func searchTerms(q string) []string {
	var terms []string
	for _, t := range splitWords(q) {
		if len([]rune(t)) >= 2 && !slices.Contains(terms, t) {
			terms = append(terms, t)
		}
	}
	return terms
}

func matchesTerms(it Item, terms []string) bool {
	text := it.Title + " " + it.Body
	if it.URL != nil {
		text += " " + *it.URL
	}
	words := splitWords(text)
	for _, t := range terms {
		if !slices.ContainsFunc(words, func(w string) bool { return strings.HasPrefix(w, t) }) {
			return false
		}
	}
	return true
}

func splitWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

type statusReq struct {
	State  string `json:"state"`
	Text   string `json:"text"`
	ItemID string `json:"itemId"`
	TaskID string `json:"taskId"`
}

func (s *Server) setStatus(w http.ResponseWriter, r *http.Request, c *connection) {
	var req statusReq
	if !decodeBody(w, r, &req) {
		return
	}
	text := strings.TrimSpace(req.Text)
	switch {
	case req.State != "idle" && req.State != "working" && req.State != "done":
		apiError(w, http.StatusBadRequest, codeValidation, "state: idle, working or done")
		return
	case len([]rune(text)) > maxStatusText:
		apiError(w, http.StatusBadRequest, codeValidation, "text: at most 200 characters")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.ItemID != "" && s.itemIndex(req.ItemID) < 0 {
		apiError(w, http.StatusNotFound, codeNotFound, "not found")
		return
	}
	st := Status{State: req.State, Text: text, At: time.Now().UTC().Truncate(time.Second)}
	if req.ItemID != "" {
		st.ItemID = ptr(req.ItemID)
	}
	if req.TaskID != "" && req.State != "idle" {
		t := s.task(req.TaskID)
		if t == nil || len(t.Runs) == 0 || t.Runs[len(t.Runs)-1].Agent.ID != c.id {
			apiError(w, http.StatusNotFound, codeNotFound, "not found")
			return
		}
		st.TaskID = ptr(t.ID)
		if st.ItemID == nil && len(t.Inputs) > 0 {
			st.ItemID = ptr(t.Inputs[0])
		}
	}
	if req.State == "idle" {
		st.ItemID = nil
	}
	s.status = st
	writeJSON(w, http.StatusOK, struct {
		Status Status `json:"status"`
	}{st})
}

type createItemReq struct {
	DeskID    string `json:"deskId"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	URL       string `json:"url"`
	VersionOf string `json:"versionOf"`
	Summary   string `json:"summary"`
	InReplyTo string `json:"inReplyTo"`
}

func (s *Server) createItem(w http.ResponseWriter, r *http.Request, c *connection) {
	var req createItemReq
	if !decodeBody(w, r, &req) {
		return
	}
	switch {
	case req.Kind != "note" && req.Kind != "link":
		apiError(w, http.StatusBadRequest, codeValidation, "kind: note or link")
		return
	case req.Kind == "note" && strings.TrimSpace(req.Title) == "" && strings.TrimSpace(req.Body) == "":
		apiError(w, http.StatusBadRequest, codeValidation, "a note needs a title or a body")
		return
	case req.Kind == "link" && !strings.HasPrefix(req.URL, "http://") && !strings.HasPrefix(req.URL, "https://"):
		apiError(w, http.StatusBadRequest, codeValidation, "url: an http or https URL")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.newAgentItem(c, req.DeskID, req.VersionOf, req.InReplyTo)
	if !ok {
		apiError(w, http.StatusNotFound, codeNotFound, "not found")
		return
	}
	it.Kind, it.Title, it.Body, it.Summary, it.UploadStatus = req.Kind, req.Title, req.Body, req.Summary, "ready"
	if req.Kind == "link" {
		it.URL = ptr(req.URL)
	}
	s.items = append(s.items, it)
	writeJSON(w, http.StatusCreated, it)
}

func (s *Server) newAgentItem(c *connection, deskID, versionOf, inReplyTo string) (Item, bool) {
	now := time.Now().UTC()
	it := Item{
		DeskID: deskID, Version: 1, Author: Author{Type: "agent", ID: ptr(c.id), Name: connectionName},
		CreatedAt: now, UpdatedAt: now,
	}
	if versionOf != "" {
		i := s.itemIndex(versionOf)
		if i < 0 {
			return Item{}, false
		}
		root := s.items[i].ID
		if s.items[i].VersionOf != nil {
			root = *s.items[i].VersionOf
		}
		for _, other := range s.items {
			if other.ID == root || other.VersionOf != nil && *other.VersionOf == root {
				it.Version = max(it.Version, other.Version+1)
			}
		}
		it.DeskID, it.VersionOf = s.items[i].DeskID, &root
	}
	if it.DeskID == "" {
		it.DeskID = InboxID
	}
	if !slices.ContainsFunc(s.desks, func(d Desk) bool { return d.ID == it.DeskID }) {
		return Item{}, false
	}
	if inReplyTo != "" {
		if s.itemIndex(inReplyTo) < 0 {
			return Item{}, false
		}
		it.InReplyTo = ptr(inReplyTo)
	}
	it.ID = s.nextID("itm")
	return it, true
}

func (s *Server) itemIndex(id string) int {
	return slices.IndexFunc(s.items, func(it Item) bool { return it.ID == id })
}

func kindFor(mimeType string) string {
	switch mimeType {
	case "image/jpeg", "image/png", "image/gif", "image/webp", "image/avif", "image/heic", "image/heif":
		return "image"
	}
	return "file"
}

func parseLimit(v string) (int, bool) {
	if v == "" {
		return defaultLimit, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > maxLimit {
		return 0, false
	}
	return n, true
}

func encodeCursor(offset int) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(offset)))
}

func decodeCursor(v string) (int, bool) {
	if v == "" {
		return 0, true
	}
	b, err := base64.RawURLEncoding.DecodeString(v)
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(string(b))
	return n, err == nil && n >= 0
}
