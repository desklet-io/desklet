package agentapi

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/httpx"
)

type s3Request struct {
	path          string
	auth          string
	contentType   string
	contentLength int64
	body          []byte
}

type fakeS3 struct {
	*httptest.Server
	mu       sync.Mutex
	requests []s3Request
	statuses map[string][]int
}

func newFakeS3(t *testing.T) *fakeS3 {
	t.Helper()
	s := &fakeS3{statuses: map[string][]int{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		s.mu.Lock()
		s.requests = append(s.requests, s3Request{path: r.URL.Path, auth: r.Header.Get("Authorization"),
			contentType: r.Header.Get("Content-Type"), contentLength: r.ContentLength, body: body})
		status := http.StatusOK
		if q := s.statuses[r.URL.Path]; len(q) > 0 {
			status, s.statuses[r.URL.Path] = q[0], q[1:]
		}
		s.mu.Unlock()
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Content-Length", "5")
			_, _ = io.WriteString(w, "bytes")
			return
		}
		w.Header().Set("ETag", fmt.Sprintf("%q", "etag"+r.URL.Path))
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *fakeS3) fail(path string, statuses ...int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statuses[path] = statuses
}

func (s *fakeS3) paths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.requests))
	for _, r := range s.requests {
		out = append(out, r.path)
	}
	return out
}

func singleUploadJSON(putURL string) string {
	return `{"id":"itm_u","item":` + sampleItemJSON + `,"expiresAt":"2026-09-28T12:00:00Z",
"put":{"url":"` + putURL + `","headers":{"Content-Type":"image/png","Content-Length":"10"},
"expiresAt":"2026-09-28T11:00:00Z"},"multipart":null}`
}

func multipartUploadJSON(base string) string {
	return `{"id":"itm_u","item":` + sampleItemJSON + `,"expiresAt":"2026-09-28T12:00:00Z","put":null,
"multipart":{"partSize":4,"expiresAt":"2026-09-28T16:00:00Z","parts":[
{"number":1,"size":4,"url":"` + base + `/b/p1?X-Amz-Signature=s1"},
{"number":2,"size":4,"url":"` + base + `/b/p2?X-Amz-Signature=s2"},
{"number":3,"size":2,"url":"` + base + `/b/p3?X-Amz-Signature=s3"}]}}`
}

type apiCall struct {
	path string
	key  string
	body string
}

type uploadAPI struct {
	mu        sync.Mutex
	calls     []apiCall
	create    string
	completes []func(w http.ResponseWriter)
}

func (a *uploadAPI) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		a.mu.Lock()
		a.calls = append(a.calls, apiCall{path: r.URL.Path, key: r.Header.Get("Idempotency-Key"), body: string(body)})
		var next func(http.ResponseWriter)
		if strings.HasSuffix(r.URL.Path, "/complete") && len(a.completes) > 0 {
			next, a.completes = a.completes[0], a.completes[1:]
		}
		a.mu.Unlock()
		switch {
		case r.URL.Path == "/api/agent/v1/uploads":
			writeJSON(w, http.StatusCreated, a.create)
		case next != nil:
			next(w)
		default:
			writeJSON(w, http.StatusOK, sampleItemJSON)
		}
	}
}

func (a *uploadAPI) completeCalls() []apiCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []apiCall
	for _, c := range a.calls {
		if strings.HasSuffix(c.path, "/complete") {
			out = append(out, c)
		}
	}
	return out
}

func respond(status int, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) { writeJSON(w, status, body) }
}

func TestClient_Upload(t *testing.T) {
	data := []byte("0123456789")
	multipartDone := `{"parts":[{"number":1,"etag":"\"etag/b/p1\""},{"number":2,"etag":"\"etag/b/p2\""},` +
		`{"number":3,"etag":"\"etag/b/p3\""}]}`

	t.Run("single", func(t *testing.T) {
		s3 := newFakeS3(t)
		api := &uploadAPI{create: singleUploadJSON(s3.URL + "/b/key?X-Amz-Signature=sig")}
		c, _ := newTestClient(t, staticTokens(), api.handler(t))

		item, err := c.Upload(t.Context(), UploadReq{Filename: "a.png", Size: 10, MIME: "image/png"}, bytes.NewReader(data))
		require.NoError(t, err)
		assert.Equal(t, sampleItem(), item)

		require.Len(t, s3.requests, 1)
		put := s3.requests[0]
		assert.Equal(t, "/b/key", put.path)
		assert.Empty(t, put.auth)
		assert.Equal(t, "image/png", put.contentType)
		assert.Equal(t, int64(10), put.contentLength)
		assert.Equal(t, data, put.body)

		require.Len(t, api.calls, 2)
		assert.JSONEq(t, `{"filename":"a.png","size":10,"mime":"image/png"}`, api.calls[0].body)
		assert.Equal(t, "/api/agent/v1/uploads/itm_u/complete", api.calls[1].path)
		assert.JSONEq(t, `{}`, api.calls[1].body)
	})

	t.Run("multipart", func(t *testing.T) {
		s3 := newFakeS3(t)
		api := &uploadAPI{create: multipartUploadJSON(s3.URL)}
		c, _ := newTestClient(t, staticTokens(), api.handler(t))

		req := UploadReq{DeskID: "dsk_1", Filename: "big.bin", Size: 10, VersionOf: "itm_0", InReplyTo: "itm_9"}
		_, err := c.Upload(t.Context(), req, bytes.NewReader(data))
		require.NoError(t, err)

		require.Len(t, s3.requests, 3)
		for i, want := range []string{"0123", "4567", "89"} {
			assert.Equal(t, want, string(s3.requests[i].body))
			assert.Equal(t, int64(len(want)), s3.requests[i].contentLength)
			assert.Empty(t, s3.requests[i].auth)
		}
		assert.JSONEq(t, `{"deskId":"dsk_1","filename":"big.bin","size":10,"versionOf":"itm_0","inReplyTo":"itm_9"}`,
			api.calls[0].body)
		assert.JSONEq(t, multipartDone, api.calls[1].body)
	})

	t.Run("part retried after 503 twice", func(t *testing.T) {
		s3 := newFakeS3(t)
		s3.fail("/b/p2", http.StatusServiceUnavailable, http.StatusServiceUnavailable)
		api := &uploadAPI{create: multipartUploadJSON(s3.URL)}
		c, w := newTestClient(t, staticTokens(), api.handler(t))

		_, err := c.Upload(t.Context(), UploadReq{Filename: "big.bin", Size: 10}, bytes.NewReader(data))
		require.NoError(t, err)
		assert.Equal(t, []string{"/b/p1", "/b/p2", "/b/p2", "/b/p2", "/b/p3"}, s3.paths())
		require.Len(t, w.slept, 2)
		assert.InDelta(t, time.Second, w.slept[0], float64(200*time.Millisecond))
		assert.InDelta(t, 2*time.Second, w.slept[1], float64(400*time.Millisecond))
		assert.JSONEq(t, multipartDone, api.calls[1].body)
	})

	t.Run("part gives up after five attempts", func(t *testing.T) {
		s3 := newFakeS3(t)
		s3.fail("/b/p1", 500, 502, 503, 504, 429, 200)
		api := &uploadAPI{create: multipartUploadJSON(s3.URL)}
		c, w := newTestClient(t, staticTokens(), api.handler(t))

		_, err := c.Upload(t.Context(), UploadReq{Filename: "big.bin", Size: 10}, bytes.NewReader(data))
		require.EqualError(t, err, "put part 1: storage status 429")
		assert.Len(t, s3.paths(), 5)
		assert.Len(t, w.slept, 4)
		assert.Empty(t, api.completeCalls())
	})

	t.Run("plain http storage link is refused", func(t *testing.T) {
		api := &uploadAPI{create: multipartUploadJSON("http://192.0.2.1")}
		c, _ := newTestClient(t, staticTokens(), api.handler(t))
		c.http.Transport = refuseHost{t: t, host: "192.0.2.1"}

		_, err := c.Upload(t.Context(), UploadReq{Filename: "big.bin", Size: 10}, bytes.NewReader(data))
		require.EqualError(t, err, "put part 1: put file: the storage link is not https")
		assert.Empty(t, api.completeCalls())
	})

	t.Run("storage 403 is not retried", func(t *testing.T) {
		s3 := newFakeS3(t)
		s3.fail("/b/key", http.StatusForbidden)
		api := &uploadAPI{create: singleUploadJSON(s3.URL + "/b/key?X-Amz-Signature=sig")}
		c, w := newTestClient(t, staticTokens(), api.handler(t))

		_, err := c.Upload(t.Context(), UploadReq{Filename: "a.png", Size: 10}, bytes.NewReader(data))
		require.EqualError(t, err, "put file: storage status 403")
		assert.Len(t, s3.paths(), 1)
		assert.Empty(t, w.slept)
	})

	t.Run("complete 503 then 200 with the same key and body", func(t *testing.T) {
		s3 := newFakeS3(t)
		api := &uploadAPI{create: multipartUploadJSON(s3.URL),
			completes: []func(http.ResponseWriter){respond(http.StatusServiceUnavailable, `{"message":"down","code":0}`)}}
		c, _ := newTestClient(t, staticTokens(), api.handler(t))

		_, err := c.Upload(t.Context(), UploadReq{Filename: "big.bin", Size: 10}, bytes.NewReader(data))
		require.NoError(t, err)
		calls := api.completeCalls()
		require.Len(t, calls, 2)
		assert.Equal(t, calls[0].key, calls[1].key)
		assert.Equal(t, calls[0].body, calls[1].body)
	})

	t.Run("complete retries 5xx until 150s", func(t *testing.T) {
		s3 := newFakeS3(t)
		fails := make([]func(http.ResponseWriter), 50)
		for i := range fails {
			fails[i] = respond(http.StatusInternalServerError, `{"message":"boom","code":0}`)
		}
		api := &uploadAPI{create: singleUploadJSON(s3.URL + "/b/key"), completes: fails}
		c, w := newTestClient(t, staticTokens(), api.handler(t))

		_, err := c.Upload(t.Context(), UploadReq{Filename: "a.png", Size: 10}, bytes.NewReader(data))
		require.EqualError(t, err, "complete upload: status 500: boom")
		var total time.Duration
		for _, d := range w.slept {
			total += d
		}
		assert.LessOrEqual(t, total, 150*time.Second)
		assert.Greater(t, total, 140*time.Second)
		assert.Len(t, api.completeCalls(), len(w.slept)+1)
	})

	t.Run("code 14 re-puts every part with a new key", func(t *testing.T) {
		s3 := newFakeS3(t)
		api := &uploadAPI{create: multipartUploadJSON(s3.URL),
			completes: []func(http.ResponseWriter){respond(http.StatusConflict, `{"message":"incomplete","code":14}`)}}
		c, _ := newTestClient(t, staticTokens(), api.handler(t))

		_, err := c.Upload(t.Context(), UploadReq{Filename: "big.bin", Size: 10}, bytes.NewReader(data))
		require.NoError(t, err)
		assert.Equal(t, []string{"/b/p1", "/b/p2", "/b/p3", "/b/p1", "/b/p2", "/b/p3"}, s3.paths())
		calls := api.completeCalls()
		require.Len(t, calls, 2)
		assert.NotEqual(t, calls[0].key, calls[1].key)
		assert.JSONEq(t, multipartDone, calls[1].body)
	})

	t.Run("code 14 twice fails", func(t *testing.T) {
		s3 := newFakeS3(t)
		incomplete := respond(http.StatusConflict, `{"message":"incomplete","code":14}`)
		api := &uploadAPI{create: singleUploadJSON(s3.URL + "/b/key"),
			completes: []func(http.ResponseWriter){incomplete, incomplete}}
		c, _ := newTestClient(t, staticTokens(), api.handler(t))

		_, err := c.Upload(t.Context(), UploadReq{Filename: "a.png", Size: 10}, bytes.NewReader(data))
		var ae *APIError
		require.ErrorAs(t, err, &ae)
		assert.Equal(t, CodeUploadIncomplete, ae.Code)
		assert.Len(t, s3.paths(), 2)
	})

	t.Run("code 15 asks to put the file again", func(t *testing.T) {
		s3 := newFakeS3(t)
		api := &uploadAPI{create: singleUploadJSON(s3.URL + "/b/key"),
			completes: []func(http.ResponseWriter){respond(http.StatusConflict, `{"message":"wrong size","code":15}`)}}
		c, _ := newTestClient(t, staticTokens(), api.handler(t))

		_, err := c.Upload(t.Context(), UploadReq{Filename: "a.png", Size: 10}, bytes.NewReader(data))
		require.EqualError(t, err, "upload failed, put the file again: complete upload: status 409: wrong size")
		var ae *APIError
		require.ErrorAs(t, err, &ae)
		assert.Equal(t, CodeUploadFailed, ae.Code)
	})

	t.Run("empty file", func(t *testing.T) {
		s3 := newFakeS3(t)
		api := &uploadAPI{create: singleUploadJSON(s3.URL + "/b/key")}
		c, _ := newTestClient(t, staticTokens(), api.handler(t))

		_, err := c.Upload(t.Context(), UploadReq{Filename: "e.txt"}, bytes.NewReader(nil))
		require.NoError(t, err)
		require.Len(t, s3.requests, 1)
		assert.Equal(t, int64(0), s3.requests[0].contentLength)
	})

	t.Run("part without ETag", func(t *testing.T) {
		noETag := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(noETag.Close)
		api := &uploadAPI{create: multipartUploadJSON(noETag.URL)}
		c, _ := newTestClient(t, staticTokens(), api.handler(t))

		_, err := c.Upload(t.Context(), UploadReq{Filename: "big.bin", Size: 10}, bytes.NewReader(data))
		require.EqualError(t, err, "put part 1: no ETag in the storage response")
		assert.Empty(t, api.completeCalls())
	})

	t.Run("cancel during part retry wait", func(t *testing.T) {
		s3 := newFakeS3(t)
		s3.fail("/b/p1", http.StatusServiceUnavailable, http.StatusServiceUnavailable)
		api := &uploadAPI{create: multipartUploadJSON(s3.URL)}
		c, _ := newTestClient(t, staticTokens(), api.handler(t))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c.sleep = func(ctx context.Context, d time.Duration) error {
			cancel()
			return httpx.Sleep(ctx, d)
		}

		_, err := c.Upload(ctx, UploadReq{Filename: "big.bin", Size: 10}, bytes.NewReader(data))
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, []string{"/b/p1"}, s3.paths())
		assert.Empty(t, api.completeCalls())
	})

	t.Run("closed listener error has no signed url", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		addr := ln.Addr().String()
		require.NoError(t, ln.Close())
		api := &uploadAPI{create: singleUploadJSON("http://" + addr +
			"/bucket/secret-key?X-Amz-Credential=cred&X-Amz-Signature=sig")}
		c, w := newTestClient(t, staticTokens(), api.handler(t))

		_, err = c.Upload(t.Context(), UploadReq{Filename: "a.png", Size: 10}, bytes.NewReader(data))
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "X-Amz")
		assert.NotContains(t, err.Error(), "secret-key")
		assert.NotContains(t, err.Error(), "/bucket")
		assert.NotContains(t, err.Error(), "sig")
		assert.Contains(t, err.Error(), addr)
		assert.Len(t, w.slept, 4)
	})
}

func TestClient_Download(t *testing.T) {
	t.Run("302 streams the body without auth", func(t *testing.T) {
		s3 := newFakeS3(t)
		c, _ := newTestClient(t, staticTokens(), func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/agent/v1/items/itm_1/download", r.URL.Path)
			assert.Equal(t, "variant=blob", r.URL.RawQuery)
			assert.Equal(t, "Bearer at1", r.Header.Get("Authorization"))
			http.Redirect(w, r, s3.URL+"/b/key?X-Amz-Signature=sig", http.StatusFound)
		})
		body, err := c.Download(t.Context(), "itm_1", 0)
		require.NoError(t, err)
		defer body.Close()
		got, err := io.ReadAll(body)
		require.NoError(t, err)
		assert.Equal(t, "bytes", string(got))
		require.Len(t, s3.requests, 1)
		assert.Empty(t, s3.requests[0].auth)
	})

	tests := []struct {
		name    string
		handler http.HandlerFunc
		wantAPI int
		wantErr string
	}{
		{
			name: "409 while uploading",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusConflict, `{"message":"still uploading","code":10}`)
			},
			wantAPI: http.StatusConflict, wantErr: "download: status 409: still uploading",
		},
		{
			name:    "missing location",
			handler: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusFound) },
			wantErr: "download: redirect status 302 without a location",
		},
		{
			name:    "2xx instead of redirect",
			handler: func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, `{}`) },
			wantErr: "download: expected a redirect, got status 200",
		},
		{
			name: "plain http storage link",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "http://192.0.2.1/b/key?X-Amz-Signature=sig", http.StatusFound)
			},
			wantErr: "download: the storage link is not https",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestClient(t, staticTokens(), tt.handler)
			c.http.Transport = refuseHost{t: t, host: "192.0.2.1"}
			body, err := c.Download(t.Context(), "itm_1", 0)
			require.EqualError(t, err, tt.wantErr)
			assert.Nil(t, body)
			var ae *APIError
			if tt.wantAPI == 0 {
				assert.NotErrorAs(t, err, &ae)
				return
			}
			require.ErrorAs(t, err, &ae)
			assert.Equal(t, tt.wantAPI, ae.Status)
		})
	}

	t.Run("closed listener error has no signed url", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		addr := ln.Addr().String()
		require.NoError(t, ln.Close())
		c, _ := newTestClient(t, staticTokens(), func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://"+addr+"/bucket/secret-key?X-Amz-Signature=secret", http.StatusFound)
		})

		body, err := c.Download(t.Context(), "itm_1", 0)
		require.Error(t, err)
		assert.Nil(t, body)
		assert.NotContains(t, err.Error(), "secret")
		assert.NotContains(t, err.Error(), "X-Amz")
		assert.NotContains(t, err.Error(), "/bucket")
		assert.Contains(t, err.Error(), addr)
	})

	t.Run("storage error names only the status", func(t *testing.T) {
		s3 := newFakeS3(t)
		s3.fail("/b/key", http.StatusForbidden)
		c, _ := newTestClient(t, staticTokens(), func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, s3.URL+"/b/key?X-Amz-Signature=sig", http.StatusFound)
		})
		_, err := c.Download(t.Context(), "itm_1", 0)
		require.EqualError(t, err, "download: storage status 403")
	})
}

func gzipBytes(t *testing.T, s string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, err := io.WriteString(zw, s)
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func newSizedStorage(t *testing.T, gz []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gzip":
			assert.Equal(t, "identity", r.Header.Get("Accept-Encoding"))
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Length", strconv.Itoa(len(gz)))
			_, _ = w.Write(gz)
		case "/chunked":
			_, _ = io.WriteString(w, "01234")
			w.(http.Flusher).Flush()
			_, _ = io.WriteString(w, "56789")
		default:
			w.Header().Set("Content-Length", "5")
			_, _ = io.WriteString(w, "bytes")
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func redirectTo(t *testing.T, target string) *Client {
	t.Helper()
	c, _ := newTestClient(t, staticTokens(), func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target, http.StatusFound)
	})
	return c
}

func TestClient_Download_encoding(t *testing.T) {
	gz := gzipBytes(t, strings.Repeat("a", 4096))
	s3 := newSizedStorage(t, gz)
	c := redirectTo(t, s3.URL+"/gzip")

	body, err := c.Download(t.Context(), "itm_1", int64(len(gz)))
	require.NoError(t, err)
	defer body.Close()
	got, err := io.ReadAll(body)
	require.NoError(t, err)
	assert.Equal(t, gz, got)
}

func TestClient_Download_size(t *testing.T) {
	s3 := newSizedStorage(t, nil)
	tests := []struct {
		name    string
		path    string
		size    int64
		want    string
		openErr bool
		readErr bool
	}{
		{name: "exact size", path: "/blob", size: 5, want: "bytes"},
		{name: "content length over the declared size", path: "/blob", size: 3, openErr: true},
		{name: "chunked body over the declared size", path: "/chunked", size: 3, want: "012", readErr: true},
		{name: "declared 0 uses the content length", path: "/blob", want: "bytes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := redirectTo(t, s3.URL+tt.path)
			body, err := c.Download(t.Context(), "itm_1", tt.size)
			if tt.openErr {
				require.ErrorIs(t, err, ErrTooLarge)
				assert.Nil(t, body)
				return
			}
			require.NoError(t, err)
			defer body.Close()

			got, err := io.ReadAll(body)
			if tt.readErr {
				require.ErrorIs(t, err, ErrTooLarge)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.want, string(got))
		})
	}
}

func TestClient_Download_stalled(t *testing.T) {
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "10")
		_, _ = io.WriteString(w, "part")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(s3.Close)
	c, _ := newTestClient(t, staticTokens(), func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, s3.URL+"/b/key", http.StatusFound)
	})
	c.downloadIdle = 50 * time.Millisecond

	body, err := c.Download(t.Context(), "itm_1", 0)
	require.NoError(t, err)
	defer body.Close()
	got, err := io.ReadAll(body)
	require.EqualError(t, err, "no data for 50ms")
	assert.Equal(t, "part", string(got))
}

func TestPutBackoff(t *testing.T) {
	for retry, base := range []time.Duration{1, 2, 4, 8, 16, 16} {
		d := putBackoff(retry)
		want := base * time.Second
		assert.GreaterOrEqual(t, d, want*8/10, strconv.Itoa(retry))
		assert.LessOrEqual(t, d, want*12/10, strconv.Itoa(retry))
	}
}
