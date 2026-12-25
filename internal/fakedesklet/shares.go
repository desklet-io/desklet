package fakedesklet

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
)

type share struct {
	code, token string
	itemIDs     []string
	downloads   int
	expires     time.Time
}

func (s *Server) AddShare(words, token string, itemIDs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shares = append(s.shares, &share{
		code: normalizeWords(words), token: token, itemIDs: slices.Clone(itemIDs), expires: time.Now().Add(shareTTL),
	})
}

func (s *Server) ShareDownloads(secret string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sh := range s.shares {
		if sh.code == normalizeWords(secret) || sh.token == secret {
			return sh.downloads
		}
	}
	return 0
}

type shareReq struct {
	Code   string `json:"code"`
	Token  string `json:"token"`
	ItemID string `json:"itemId"`
}

type shareItem struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	URL   string `json:"url,omitempty"`
	Size  int64  `json:"size,omitempty"`
	MIME  string `json:"mime,omitempty"`
}

func (s *Server) openShare(w http.ResponseWriter, r *http.Request) {
	var req shareReq
	if !decodeBody(w, r, &req) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sh, ok := s.findShare(w, req)
	if !ok {
		return
	}
	out := struct {
		Items     []shareItem `json:"items"`
		ExpiresAt time.Time   `json:"expiresAt"`
	}{Items: []shareItem{}, ExpiresAt: sh.expires.UTC().Truncate(time.Second)}
	for _, id := range sh.itemIDs {
		i := s.itemIndex(id)
		if i < 0 {
			continue
		}
		it := s.items[i]
		si := shareItem{ID: it.ID, Kind: it.Kind, Title: it.Title}
		if it.Kind == "note" {
			si.Body = it.Body
		}
		if it.URL != nil {
			si.URL = *it.URL
		}
		if it.File != nil {
			si.Size, si.MIME = it.File.Size, it.File.MIME
		}
		out.Items = append(out.Items, si)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) shareDownload(w http.ResponseWriter, r *http.Request) {
	var req shareReq
	if !decodeBody(w, r, &req) {
		return
	}
	if req.ItemID == "" {
		apiError(w, http.StatusBadRequest, codeValidation, "itemId: required")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sh, ok := s.findShare(w, req)
	if !ok {
		return
	}
	i := s.itemIndex(req.ItemID)
	if !slices.Contains(sh.itemIDs, req.ItemID) || i < 0 || s.items[i].File == nil {
		apiError(w, http.StatusNotFound, codeNotFound, "not found")
		return
	}
	sh.downloads++
	sig := randomHex()
	s.signatures[sig] = req.ItemID
	q := url.Values{"X-Amz-Algorithm": {"AWS4-HMAC-SHA256"}, "X-Amz-Expires": {"600"}, "X-Amz-Signature": {sig}}
	writeJSON(w, http.StatusOK, struct {
		URL       string    `json:"url"`
		ExpiresAt time.Time `json:"expiresAt"`
	}{s.s3.URL + "/bucket/blobs/" + req.ItemID + "?" + q.Encode(), time.Now().UTC().Add(10 * time.Minute).Truncate(time.Second)})
}

func (s *Server) findShare(w http.ResponseWriter, req shareReq) (*share, bool) {
	if (req.Code == "") == (req.Token == "") {
		apiError(w, http.StatusBadRequest, codeValidation, "exactly one of code and token is required")
		return nil, false
	}
	code := normalizeWords(req.Code)
	for _, sh := range s.shares {
		if req.Code != "" && sh.code != code || req.Token != "" && sh.token != req.Token {
			continue
		}
		if time.Now().After(sh.expires) || sh.downloads >= shareMaxLoads {
			break
		}
		return sh, true
	}
	apiError(w, http.StatusBadRequest, codeInvalidToken, "invalid or expired code")
	return nil, false
}

func normalizeWords(code string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(code), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.Is(unicode.Pd, r) || r == '.' || r == ','
	}), "-")
}
