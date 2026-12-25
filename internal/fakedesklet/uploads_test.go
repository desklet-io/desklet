package fakedesklet

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServer_uploadSingle(t *testing.T) {
	s := New(t, Opts{MaxFileSize: 100})
	access, _ := s.IssueTokens(ModeAppend)
	blob := []byte("\x89PNG fake image")

	var up map[string]any
	status := postJSON(t, s.URL()+APIPrefix+"/uploads", access,
		fmt.Sprintf(`{"filename":"cat.png","size":%d,"mime":"image/png","deskId":%q}`, len(blob), WorkDeskID), &up)
	require.Equal(t, http.StatusCreated, status)
	require.Nil(t, up["multipart"])
	item := up["item"].(map[string]any)
	assert.Equal(t, "image", item["kind"])
	assert.Equal(t, "uploading", item["uploadStatus"])
	assert.Empty(t, listPage(t, s, access, WorkDeskID, "").Items, "uploading items are not listed")

	put := up["put"].(map[string]any)
	putURL := put["url"].(string)
	assert.Equal(t, map[string]any{"Content-Type": "image/png"}, put["headers"])
	assert.Equal(t, http.StatusForbidden, putObject(t, putURL, blob, "Bearer x"), "a bearer on the presigned PUT")
	assert.Equal(t, http.StatusBadRequest, putObject(t, putURL, blob[:3], ""), "a short body")

	id := up["id"].(string)
	var out map[string]any
	assert.Equal(t, http.StatusConflict, postJSON(t, s.URL()+APIPrefix+"/uploads/"+id+"/complete", access, `{}`, &out))
	assert.InDelta(t, 14, out["code"], 0)

	require.Equal(t, http.StatusOK, putObject(t, putURL, blob, ""))
	var done map[string]any
	require.Equal(t, http.StatusOK, postJSON(t, s.URL()+APIPrefix+"/uploads/"+id+"/complete", access, `{}`, &done))
	assert.Equal(t, "ready", done["uploadStatus"])
	assert.Equal(t, []string{item["id"].(string)}, listPage(t, s, access, WorkDeskID, "").ids())
	assert.Equal(t, http.StatusOK, postJSON(t, s.URL()+APIPrefix+"/uploads/"+id+"/complete", access, `{}`, nil),
		"complete is idempotent")

	var file map[string]any
	require.Equal(t, http.StatusCreated, postJSON(t, s.URL()+APIPrefix+"/uploads", access,
		`{"filename":"notes.txt","size":3}`, &file))
	assert.Equal(t, "file", file["item"].(map[string]any)["kind"])
	assert.Equal(t, "application/octet-stream", file["item"].(map[string]any)["file"].(map[string]any)["mime"])

	errs := []struct {
		name, body   string
		status, code int
	}{
		{name: "empty file", body: `{"filename":"a","size":0}`, status: 400, code: 4},
		{name: "no filename", body: `{"size":3}`, status: 400, code: 4},
		{name: "too large", body: `{"filename":"a","size":101}`, status: 403, code: 11},
		{name: "unknown desk", body: `{"filename":"a","size":1,"deskId":"dsk_404"}`, status: 404, code: 3},
	}
	for _, tc := range errs {
		t.Run(tc.name, func(t *testing.T) {
			var out map[string]any
			assert.Equal(t, tc.status, postJSON(t, s.URL()+APIPrefix+"/uploads", access, tc.body, &out))
			assert.InDelta(t, tc.code, out["code"], 0)
		})
	}
}

func TestServer_uploadMultipart(t *testing.T) {
	s := New(t, Opts{MultipartThreshold: 8, PartSize: 4})
	access, _ := s.IssueTokens(ModeAppend)
	blob := []byte("0123456789")

	var up struct {
		ID        string `json:"id"`
		Put       any    `json:"put"`
		Multipart struct {
			PartSize int64 `json:"partSize"`
			Parts    []struct {
				Number int    `json:"number"`
				Size   int64  `json:"size"`
				URL    string `json:"url"`
			} `json:"parts"`
		} `json:"multipart"`
	}
	require.Equal(t, http.StatusCreated, postJSON(t, s.URL()+APIPrefix+"/uploads", access,
		`{"filename":"data.bin","size":10}`, &up))
	assert.Nil(t, up.Put)
	assert.EqualValues(t, 4, up.Multipart.PartSize)
	require.Len(t, up.Multipart.Parts, 3)
	assert.EqualValues(t, 2, up.Multipart.Parts[2].Size)

	parts := make([]string, 0, len(up.Multipart.Parts))
	for _, p := range up.Multipart.Parts {
		chunk := blob[(p.Number-1)*4 : (p.Number-1)*4+int(p.Size)]
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, p.URL, bytes.NewReader(chunk))
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusOK, resp.StatusCode)
		parts = append(parts, fmt.Sprintf(`{"number":%d,"etag":%q}`, p.Number, resp.Header.Get("ETag")))
	}

	complete := s.URL() + APIPrefix + "/uploads/" + up.ID + "/complete"
	var out map[string]any
	assert.Equal(t, http.StatusConflict, postJSON(t, complete, access, `{"parts":[`+parts[0]+`]}`, &out))
	assert.InDelta(t, 14, out["code"], 0)

	var item map[string]any
	require.Equal(t, http.StatusOK, postJSON(t, complete, access, `{"parts":[`+strings.Join(parts, ",")+`]}`, &item))
	assert.Equal(t, "ready", item["uploadStatus"])

	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		s.URL()+APIPrefix+"/items/"+item["id"].(string)+"/download", http.NoBody)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+access)
	resp, err := c.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	resp = do(t, resp.Header.Get("Location"), "")
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, blob, got)
}
