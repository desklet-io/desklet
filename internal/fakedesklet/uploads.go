package fakedesklet

import (
	"crypto/md5" //nolint:gosec // G501
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type upload struct {
	id, itemID string
	size       int64
	partSize   int64
	parts      int
	blob       []byte
	received   map[int][]byte
}

func (s *Server) serveBlob(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("id")
	i := slices.IndexFunc(s.items, func(it Item) bool { return it.ID == id })
	if r.Header.Get("Authorization") != "" || s.signatures[r.URL.Query().Get("X-Amz-Signature")] != id || i < 0 {
		s3Error(w, http.StatusForbidden, "AccessDenied")
		return
	}
	it := s.items[i]
	w.Header().Set("Content-Type", it.File.MIME)
	w.Header().Set("Content-Length", strconv.Itoa(len(it.Blob)))
	_, _ = w.Write(it.Blob)
}

type createUploadReq struct {
	DeskID    string `json:"deskId"`
	Filename  string `json:"filename"`
	Size      int64  `json:"size"`
	MIME      string `json:"mime"`
	VersionOf string `json:"versionOf"`
	Summary   string `json:"summary"`
	InReplyTo string `json:"inReplyTo"`
}

type completeUploadReq struct {
	Parts []struct {
		Number int    `json:"number"`
		ETag   string `json:"etag"`
	} `json:"parts"`
}

type uploadPut struct {
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers"`
	ExpiresAt time.Time         `json:"expiresAt"`
}

type uploadPart struct {
	Number int    `json:"number"`
	Size   int64  `json:"size"`
	URL    string `json:"url"`
}

type uploadMultipart struct {
	PartSize  int64        `json:"partSize"`
	ExpiresAt time.Time    `json:"expiresAt"`
	Parts     []uploadPart `json:"parts"`
}

type uploadResponse struct {
	ID        string           `json:"id"`
	Item      Item             `json:"item"`
	ExpiresAt time.Time        `json:"expiresAt"`
	Put       *uploadPut       `json:"put"`
	Multipart *uploadMultipart `json:"multipart"`
}

func (s *Server) createUpload(w http.ResponseWriter, r *http.Request, c *connection) {
	var req createUploadReq
	if !decodeBody(w, r, &req) {
		return
	}
	switch {
	case strings.TrimSpace(req.Filename) == "":
		apiError(w, http.StatusBadRequest, codeValidation, "filename: required")
		return
	case req.Size < 1:
		apiError(w, http.StatusBadRequest, codeValidation, "size: at least 1 byte")
		return
	case s.opts.MaxFileSize > 0 && req.Size > s.opts.MaxFileSize:
		writeJSON(w, http.StatusForbidden, struct {
			Message string `json:"message"`
			Code    int    `json:"code"`
			Limit   string `json:"limit"`
			Max     int64  `json:"max"`
		}{"the file is too large", 11, "file_size", s.opts.MaxFileSize})
		return
	}
	mimeType := req.MIME
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.newAgentItem(c, req.DeskID, req.VersionOf, req.InReplyTo)
	if !ok {
		apiError(w, http.StatusNotFound, codeNotFound, "not found")
		return
	}
	it.Kind, it.Title, it.Summary, it.UploadStatus = kindFor(mimeType), req.Filename, req.Summary, "uploading"
	it.File = &File{Size: req.Size, MIME: mimeType}
	s.items = append(s.items, it)

	up := &upload{id: s.nextID("upl"), itemID: it.ID, size: req.Size, received: map[int][]byte{}}
	s.uploads[up.id] = up
	expires := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	resp := uploadResponse{ID: up.id, Item: it, ExpiresAt: expires.Add(time.Hour)}
	if req.Size <= s.opts.MultipartThreshold {
		resp.Put = &uploadPut{
			URL: s.sign("uploads/" + up.id), Headers: map[string]string{"Content-Type": mimeType}, ExpiresAt: expires,
		}
		writeJSON(w, http.StatusCreated, resp)
		return
	}
	up.partSize = s.opts.PartSize
	up.parts = int((req.Size + up.partSize - 1) / up.partSize)
	mp := &uploadMultipart{PartSize: up.partSize, ExpiresAt: expires}
	for n := 1; n <= up.parts; n++ {
		key := "uploads/" + up.id + "/parts/" + strconv.Itoa(n)
		mp.Parts = append(mp.Parts, uploadPart{Number: n, Size: up.partLen(n), URL: s.sign(key)})
	}
	resp.Multipart = mp
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) completeUpload(w http.ResponseWriter, r *http.Request, _ *connection) {
	var req completeUploadReq
	if !decodeBody(w, r, &req) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	up, ok := s.uploads[r.PathValue("id")]
	if !ok {
		apiError(w, http.StatusNotFound, codeNotFound, "not found")
		return
	}
	i := s.itemIndex(up.itemID)
	if s.items[i].UploadStatus == "ready" {
		writeJSON(w, http.StatusOK, s.items[i])
		return
	}
	blob := up.blob
	if up.parts > 0 {
		etags := map[int]string{}
		for _, p := range req.Parts {
			etags[p.Number] = p.ETag
		}
		blob = nil
		for n := 1; n <= up.parts; n++ {
			part, ok := up.received[n]
			if !ok || etags[n] != etag(part) {
				apiError(w, http.StatusConflict, codeUploadIncomplete, "the upload is incomplete")
				return
			}
			blob = append(blob, part...)
		}
	}
	if int64(len(blob)) != up.size {
		apiError(w, http.StatusConflict, codeUploadIncomplete, "the upload is incomplete")
		return
	}
	s.items[i].Blob, s.items[i].UploadStatus = blob, "ready"
	s.items[i].UpdatedAt = time.Now().UTC()
	writeJSON(w, http.StatusOK, s.items[i])
}

func (s *Server) putObject(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s3Error(w, http.StatusBadRequest, "IncompleteBody")
		return
	}
	key, part := "uploads/"+r.PathValue("id"), 0
	if n := r.PathValue("n"); n != "" {
		key += "/parts/" + n
		part, _ = strconv.Atoi(n)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	up, ok := s.uploads[r.PathValue("id")]
	if r.Header.Get("Authorization") != "" || s.signatures[r.URL.Query().Get("X-Amz-Signature")] != key || !ok {
		s3Error(w, http.StatusForbidden, "AccessDenied")
		return
	}
	want := up.size
	if part > 0 {
		want = up.partLen(part)
	}
	if int64(len(body)) != want {
		s3Error(w, http.StatusBadRequest, "IncompleteBody")
		return
	}
	if part > 0 {
		up.received[part] = body
	} else {
		up.blob = body
	}
	w.Header().Set("ETag", etag(body))
	w.WriteHeader(http.StatusOK)
}

func (u *upload) partLen(n int) int64 {
	return min(u.partSize, u.size-int64(n-1)*u.partSize)
}

func (s *Server) sign(key string) string {
	sig := randomHex()
	s.signatures[sig] = key
	q := url.Values{"X-Amz-Algorithm": {"AWS4-HMAC-SHA256"}, "X-Amz-Expires": {"3600"}, "X-Amz-Signature": {sig}}
	return s.s3.URL + "/bucket/" + key + "?" + q.Encode()
}

func etag(b []byte) string {
	sum := md5.Sum(b) //nolint:gosec // S3 ETags are MD5
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func s3Error(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = w.Write([]byte("<Error><Code>" + code + "</Code></Error>"))
}
