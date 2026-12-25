package fakedesklet

import (
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServer_share(t *testing.T) {
	s := New(t, Opts{})
	blob := []byte("shared bytes")
	file := s.AddItem(Item{Title: "a.txt", Blob: blob, File: &File{Size: int64(len(blob)), MIME: "text/plain"}})
	note := s.AddItem(Item{Title: "memo", Body: "hello"})
	link := s.AddItem(Item{Kind: "link", Title: "site", URL: ptr("https://example.com")})
	other := s.AddItem(Item{Title: "other.bin", Blob: []byte("x")})
	s.AddShare("Apple Banana Cherry Date", "tok123", []string{file.ID, note.ID, link.ID})

	var red struct {
		Items []struct {
			ID    string `json:"id"`
			Kind  string `json:"kind"`
			Title string `json:"title"`
			Body  string `json:"body"`
			URL   string `json:"url"`
			Size  int64  `json:"size"`
			MIME  string `json:"mime"`
		} `json:"items"`
		ExpiresAt time.Time `json:"expiresAt"`
	}
	require.Equal(t, http.StatusOK, postJSON(t, s.URL()+"/api/share/open", "", `{"code":"apple.banana—cherry date"}`, &red))
	require.Len(t, red.Items, 3)
	assert.Equal(t, file.ID, red.Items[0].ID)
	assert.Equal(t, int64(len(blob)), red.Items[0].Size)
	assert.Equal(t, "text/plain", red.Items[0].MIME)
	assert.Empty(t, red.Items[0].Body)
	assert.Equal(t, "hello", red.Items[1].Body)
	assert.Equal(t, "https://example.com", red.Items[2].URL)
	assert.True(t, red.ExpiresAt.After(time.Now()))
	assert.Zero(t, s.ShareDownloads("tok123"))

	var dl struct {
		URL string `json:"url"`
	}
	require.Equal(t, http.StatusOK,
		postJSON(t, s.URL()+"/api/share/download", "", `{"token":"tok123","itemId":"`+file.ID+`"}`, &dl))
	resp := do(t, dl.URL, "")
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, blob, got)
	assert.Equal(t, 1, s.ShareDownloads("apple-banana-cherry-date"))

	errs := []struct {
		name, path, body string
		status, code     int
	}{
		{name: "unknown code", path: "open", body: `{"code":"a-b-c-d"}`, status: 400, code: 9},
		{name: "both secrets", path: "open", body: `{"code":"apple-banana-cherry-date","token":"tok123"}`, status: 400, code: 4},
		{name: "no item", path: "download", body: `{"token":"tok123"}`, status: 400, code: 4},
		{name: "item not shared", path: "download", body: `{"token":"tok123","itemId":"` + other.ID + `"}`, status: 404, code: 3},
	}
	for _, tt := range errs {
		t.Run(tt.name, func(t *testing.T) {
			var out map[string]any
			assert.Equal(t, tt.status, postJSON(t, s.URL()+"/api/share/"+tt.path, "", tt.body, &out))
			assert.InDelta(t, tt.code, out["code"], 0)
		})
	}
	assert.Equal(t, 1, s.ShareDownloads("tok123"))
	for _, r := range s.Requests() {
		assert.False(t, r.Auth)
	}
}
