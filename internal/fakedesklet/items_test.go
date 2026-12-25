package fakedesklet

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServer_listItems(t *testing.T) {
	s := New(t, Opts{})
	access, _ := s.IssueTokens(ModeAppend)
	old := time.Now().Add(-3 * time.Hour).UTC().Truncate(time.Second)
	done := time.Now().UTC()
	oldNote := s.AddItem(Item{Title: "old note", CreatedAt: old})
	link := s.AddItem(Item{Kind: "link", Title: "link", URL: ptr("https://example.com")})
	doneNote := s.AddItem(Item{Title: "done note", DoneAt: &done})
	s.AddItem(Item{DeskID: WorkDeskID, Title: "work"})
	fresh := s.AddItem(Item{Title: "fresh"})

	tests := []struct {
		name, desk, query string
		want              []string
		next              bool
	}{
		{name: "inbox, newest first", desk: InboxID, want: []string{fresh.ID, link.ID, oldNote.ID}},
		{name: "kind", desk: InboxID, query: "kind=link", want: []string{link.ID}},
		{name: "since", desk: InboxID, query: "since=" + url.QueryEscape(old.Add(time.Hour).Format(time.RFC3339)),
			want: []string{fresh.ID, link.ID}},
		{name: "done only", desk: InboxID, query: "done=only", want: []string{doneNote.ID}},
		{name: "done include", desk: InboxID, query: "done=include",
			want: []string{fresh.ID, doneNote.ID, link.ID, oldNote.ID}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page := listPage(t, s, access, tt.desk, tt.query)
			assert.Equal(t, tt.want, page.ids())
			assert.Equal(t, tt.next, page.NextCursor != nil)
		})
	}

	t.Run("cursor paging", func(t *testing.T) {
		first := listPage(t, s, access, InboxID, "limit=2")
		require.NotNil(t, first.NextCursor)
		second := listPage(t, s, access, InboxID, "limit=2&cursor="+*first.NextCursor)
		assert.Equal(t, []string{oldNote.ID}, second.ids())
		assert.Nil(t, second.NextCursor)
	})

	errs := []struct {
		name, desk, query string
		status, code      int
	}{
		{name: "bad since", desk: InboxID, query: "since=yesterday", status: 400, code: 4},
		{name: "bad kind", desk: InboxID, query: "kind=video", status: 400, code: 4},
		{name: "bad done", desk: InboxID, query: "done=maybe", status: 400, code: 4},
		{name: "bad limit", desk: InboxID, query: "limit=201", status: 400, code: 4},
		{name: "bad cursor", desk: InboxID, query: "cursor=%21", status: 400, code: 4},
		{name: "unknown desk", desk: "dsk_404", status: 404, code: 3},
	}
	for _, tt := range errs {
		t.Run(tt.name, func(t *testing.T) {
			var out map[string]any
			status := get(t, s.URL()+APIPrefix+"/desks/"+tt.desk+"/items?"+tt.query, access, &out)
			assert.Equal(t, tt.status, status)
			assert.InDelta(t, tt.code, out["code"], 0)
		})
	}
}

func TestServer_getItem(t *testing.T) {
	s := New(t, Opts{})
	access, _ := s.IssueTokens(ModeAppend)
	it := s.AddItem(Item{Title: "hello", Body: "world"})

	resp := do(t, s.URL()+APIPrefix+"/items/"+it.ID, access)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(body, &got))
	for _, key := range []string{"id", "deskId", "kind", "title", "body", "url", "file", "pinned", "color", "author",
		"editedBy", "editedAt", "versionOf", "version", "uploadStatus", "doneAt", "inReplyTo", "createdAt", "updatedAt"} {
		assert.Contains(t, got, key)
	}
	assert.Equal(t, InboxID, got["deskId"])
	assert.Equal(t, "ready", got["uploadStatus"])

	var missing map[string]any
	assert.Equal(t, http.StatusNotFound, get(t, s.URL()+APIPrefix+"/items/itm_404", access, &missing))
	assert.InDelta(t, 3, missing["code"], 0)
}

func TestServer_download(t *testing.T) {
	s := New(t, Opts{})
	access, _ := s.IssueTokens(ModeRead)
	blob := []byte("%PDF-1.7 fake")
	file := s.AddItem(Item{Title: "paper.pdf", Blob: blob, File: &File{Size: int64(len(blob)), MIME: "application/pdf"}})
	uploading := s.AddItem(Item{Title: "big.bin", Blob: []byte("x"), UploadStatus: "uploading"})
	assert.Equal(t, "file", file.Kind)
	assert.Equal(t, "application/octet-stream", uploading.File.MIME)

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		s.URL()+APIPrefix+"/items/"+file.ID+"/download?variant=blob", http.NoBody)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+access)
	resp, err := client.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusFound, resp.StatusCode)
	loc := resp.Header.Get("Location")
	assert.True(t, strings.HasPrefix(loc, s.S3URL()+"/bucket/blobs/"+file.ID+"?"), loc)

	resp = do(t, loc, "")
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "application/pdf", resp.Header.Get("Content-Type"))
	assert.Equal(t, blob, body)

	resp = do(t, loc, access)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "a bearer on the presigned URL")

	resp = do(t, s.S3URL()+"/bucket/blobs/"+file.ID+"?X-Amz-Signature=forged", "")
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)

	errs := []struct {
		name, id, query string
		status, code    int
	}{
		{name: "uploading", id: uploading.ID, status: 409, code: 10},
		{name: "unknown", id: "itm_404", status: 404, code: 3},
		{name: "bad variant", id: file.ID, query: "variant=raw", status: 400, code: 4},
	}
	for _, tt := range errs {
		t.Run(tt.name, func(t *testing.T) {
			var out map[string]any
			status := get(t, s.URL()+APIPrefix+"/items/"+tt.id+"/download?"+tt.query, access, &out)
			assert.Equal(t, tt.status, status)
			assert.InDelta(t, tt.code, out["code"], 0)
		})
	}
}

func TestServer_createItem(t *testing.T) {
	s := New(t, Opts{})
	access, _ := s.IssueTokens(ModeAppend)
	orig := s.AddItem(Item{Title: "draft", DeskID: WorkDeskID})

	var note map[string]any
	status := postJSON(t, s.URL()+APIPrefix+"/items", access,
		`{"kind":"note","title":"Plan","body":"text","inReplyTo":"`+orig.ID+`"}`, &note)
	require.Equal(t, http.StatusCreated, status)
	assert.Equal(t, "note", note["kind"])
	assert.Equal(t, InboxID, note["deskId"])
	assert.Equal(t, orig.ID, note["inReplyTo"])
	assert.Equal(t, map[string]any{"type": "agent", "id": "agt_3", "name": "Desklet CLI"}, note["author"])

	var link map[string]any
	status = postJSON(t, s.URL()+APIPrefix+"/items", access,
		`{"kind":"link","url":"https://example.com","versionOf":"`+orig.ID+`"}`, &link)
	require.Equal(t, http.StatusCreated, status)
	assert.Equal(t, "https://example.com", link["url"])
	assert.Equal(t, WorkDeskID, link["deskId"])
	assert.Equal(t, orig.ID, link["versionOf"])
	assert.InDelta(t, 2, link["version"], 0)

	errs := []struct {
		name, body   string
		status, code int
	}{
		{name: "empty note", body: `{"kind":"note","title":" "}`, status: 400, code: 4},
		{name: "bad kind", body: `{"kind":"file"}`, status: 400, code: 4},
		{name: "bad url", body: `{"kind":"link","url":"ftp://x"}`, status: 400, code: 4},
		{name: "unknown desk", body: `{"kind":"note","body":"x","deskId":"dsk_404"}`, status: 404, code: 3},
		{name: "unknown original", body: `{"kind":"note","body":"x","versionOf":"itm_404"}`, status: 404, code: 3},
	}
	for _, tc := range errs {
		t.Run(tc.name, func(t *testing.T) {
			var out map[string]any
			assert.Equal(t, tc.status, postJSON(t, s.URL()+APIPrefix+"/items", access, tc.body, &out))
			assert.InDelta(t, tc.code, out["code"], 0)
		})
	}
}

func TestServer_readModeWrites(t *testing.T) {
	s := New(t, Opts{})
	access, _ := s.IssueTokens(ModeRead)
	for _, path := range []string{"/items", "/uploads", "/uploads/upl_1/complete"} {
		var out map[string]any
		assert.Equal(t, http.StatusForbidden, postJSON(t, s.URL()+APIPrefix+path, access, `{}`, &out), path)
		assert.InDelta(t, 16, out["code"], 0, path)
	}
}

func TestServer_search(t *testing.T) {
	s := New(t, Opts{})
	access, _ := s.IssueTokens(ModeRead)
	review := s.AddItem(Item{Title: "landing-review.md", Body: "Hero copy"})
	link := s.AddItem(Item{DeskID: WorkDeskID, Kind: "link", Title: "Docs", URL: ptr("https://example.com/landing")})
	s.AddItem(Item{Title: "other"})

	tests := []struct {
		name, query string
		want        []string
	}{
		{name: "title prefix", query: "q=land", want: []string{link.ID, review.ID}},
		{name: "every term", query: "q=landing+hero", want: []string{review.ID}},
		{name: "body, other case", query: "q=COPY", want: []string{review.ID}},
		{name: "two desks", query: "q=landing&desk=" + WorkDeskID + "&desk=" + InboxID, want: []string{link.ID, review.ID}},
		{name: "kind", query: "q=landing&kind=link", want: []string{link.ID}},
		{name: "limit", query: "q=landing&limit=1", want: []string{link.ID}},
		{name: "limit clamped", query: "q=landing&limit=500", want: []string{link.ID, review.ID}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var page itemPage
			require.Equal(t, http.StatusOK, get(t, s.URL()+APIPrefix+"/search?"+tc.query, access, &page))
			assert.Equal(t, tc.want, page.ids())
		})
	}

	for query, status := range map[string]int{
		"q=a": 400, "q=ab&kind=x": 400, "q=ab&limit=0": 400, "q=ab&desk=dsk_99": 404,
	} {
		var out map[string]any
		assert.Equal(t, status, get(t, s.URL()+APIPrefix+"/search?"+query, access, &out), query)
	}
}

func TestServer_setStatus(t *testing.T) {
	s := New(t, Opts{})
	access, _ := s.IssueTokens(ModeRead)
	shot := s.AddItem(Item{Kind: "image", Title: "shot.png"})

	type statusResp struct {
		Status Status `json:"status"`
	}
	var resp statusResp
	require.Equal(t, http.StatusOK, postJSON(t, s.URL()+APIPrefix+"/status", access,
		`{"state":"working","text":" Reviewing ","itemId":"`+shot.ID+`"}`, &resp))
	assert.Equal(t, "working", resp.Status.State)
	assert.Equal(t, "Reviewing", resp.Status.Text)
	assert.Equal(t, ptr(shot.ID), resp.Status.ItemID)

	resp = statusResp{}
	require.Equal(t, http.StatusOK, postJSON(t, s.URL()+APIPrefix+"/status", access,
		`{"state":"idle","itemId":"`+shot.ID+`"}`, &resp))
	assert.Nil(t, resp.Status.ItemID)

	for body, status := range map[string]int{
		`{"state":"busy"}`: 400,
		`{"state":"working","text":"` + strings.Repeat("x", 201) + `"}`: 400,
		`{"state":"working","itemId":"itm_99"}`:                         404,
		`{"state":"working","taskId":"tsk_99"}`:                         404,
	} {
		var out map[string]any
		assert.Equal(t, status, postJSON(t, s.URL()+APIPrefix+"/status", access, body, &out), body)
	}
}
