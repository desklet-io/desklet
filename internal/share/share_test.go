package share

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/agentapi"
)

func TestNormalize(t *testing.T) {
	tests := []struct {
		name, in, want, err string
	}{
		{name: "spaces", in: "  apple  banana cherry\tdelta ", want: "apple-banana-cherry-delta"},
		{name: "dots and commas", in: "apple.banana,cherry. delta", want: "apple-banana-cherry-delta"},
		{name: "em and en dash", in: "apple—banana–cherry-delta", want: "apple-banana-cherry-delta"},
		{name: "mixed case", in: "Apple BANANA cherry Delta", want: "apple-banana-cherry-delta"},
		{name: "3 words", in: "apple banana cherry", err: "a share code is 4 words"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Normalize(tt.in)
			if tt.err != "" {
				require.EqualError(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestParseLink(t *testing.T) {
	tests := []struct {
		name, in, origin, token string
		ok                      bool
	}{
		{name: "https", in: "https://desklet.io/r#t=tok123", origin: "https://desklet.io", token: "tok123", ok: true},
		{name: "http with port", in: "http://localhost:8080/r#t=tok", origin: "http://localhost:8080", token: "tok", ok: true},
		{name: "app path", in: "https://desklet.io/app/r#t=tok123", origin: "https://desklet.io", token: "tok123", ok: true},
		{name: "trailing slash", in: "https://desklet.io/app/r/#t=tok123", origin: "https://desklet.io", token: "tok123", ok: true},
		{name: "scheme-less", in: "desklet.io/r#t=tok123", origin: "https://desklet.io", token: "tok123", ok: true},
		{name: "token in the query", in: "https://desklet.io/r?t=tok123"},
		{name: "foreign path", in: "https://desklet.io/x#t=tok123"},
		{name: "plain http", in: "http://desklet.io/r#t=tok"},
		{name: "words", in: "apple banana cherry delta"},
		{name: "bare word", in: "apple"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			origin, token, ok := ParseLink(tt.in)
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.origin, origin)
			assert.Equal(t, tt.token, token)
		})
	}
}

type capturedReq struct {
	path, auth, ua, contentType string
	body                        map[string]any
}

func newServer(t *testing.T, status int, headers map[string]string, resp string) (*httptest.Server, *[]capturedReq) {
	t.Helper()
	var reqs []capturedReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		var body map[string]any
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		reqs = append(reqs, capturedReq{path: r.URL.Path, auth: r.Header.Get("Authorization"),
			ua: r.Header.Get("User-Agent"), contentType: r.Header.Get("Content-Type"), body: body})
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, resp)
	}))
	t.Cleanup(srv.Close)
	return srv, &reqs
}

const redemptionJSON = `{"items":[
{"id":"itm_1","kind":"note","title":"n","createdAt":"2026-09-28T10:00:00Z","body":"hello"},
{"id":"itm_2","kind":"link","title":"l","createdAt":"2026-09-28T10:00:00Z","url":"https://example.com"},
{"id":"itm_3","kind":"file","title":"f.pdf","createdAt":"2026-09-28T10:00:00Z","size":123,"mime":"application/pdf"}],
"expiresAt":"2026-09-29T10:00:00Z","downloadsLeft":50}`

func TestClient_Redeem(t *testing.T) {
	t.Run("code", func(t *testing.T) {
		srv, reqs := newServer(t, http.StatusOK, nil, redemptionJSON)
		c := New(Opts{BaseURL: srv.URL + "/"})
		got, err := c.Redeem(t.Context(), Secret{Code: "apple-banana-cherry-delta"})
		require.NoError(t, err)
		require.Len(t, *reqs, 1)
		r := (*reqs)[0]
		assert.Equal(t, "/api/share/open", r.path)
		assert.Empty(t, r.auth)
		assert.Equal(t, "application/json", r.contentType)
		assert.Equal(t, map[string]any{"code": "apple-banana-cherry-delta"}, r.body)
		assert.Equal(t, Redemption{
			Items: []Item{
				{ID: "itm_1", Kind: "note", Title: "n", Body: "hello"},
				{ID: "itm_2", Kind: "link", Title: "l", URL: "https://example.com"},
				{ID: "itm_3", Kind: "file", Title: "f.pdf", Size: 123, MIME: "application/pdf"},
			},
			ExpiresAt: time.Date(2026, 9, 29, 10, 0, 0, 0, time.UTC),
		}, got)
	})

	t.Run("token", func(t *testing.T) {
		srv, reqs := newServer(t, http.StatusOK, nil, `{"items":[],"expiresAt":"2026-09-29T10:00:00Z"}`)
		_, err := New(Opts{BaseURL: srv.URL}).Redeem(t.Context(), Secret{Token: "tok123"})
		require.NoError(t, err)
		assert.Equal(t, map[string]any{"token": "tok123"}, (*reqs)[0].body)
	})

	t.Run("rate limited", func(t *testing.T) {
		srv, reqs := newServer(t, http.StatusTooManyRequests, map[string]string{"Retry-After": "30"},
			`{"message":"too many attempts","code":6}`)
		_, err := New(Opts{BaseURL: srv.URL}).Redeem(t.Context(), Secret{Code: "a-b-c-d"})
		var ae *agentapi.APIError
		require.ErrorAs(t, err, &ae)
		assert.Equal(t, agentapi.CodeRateLimited, ae.Code)
		assert.Equal(t, 30*time.Second, ae.RetryAfter)
		assert.Len(t, *reqs, 1)
	})
}

func TestClient_ItemURL(t *testing.T) {
	t.Run("ok", func(t *testing.T) {
		srv, reqs := newServer(t, http.StatusOK, nil,
			`{"url":"https://s3.example/blob?X-Amz-Signature=x","expiresAt":"2026-09-28T10:10:00Z"}`)
		got, err := New(Opts{BaseURL: srv.URL}).ItemURL(t.Context(), Secret{Code: "a-b-c-d"}, "itm_3")
		require.NoError(t, err)
		assert.Equal(t, "https://s3.example/blob?X-Amz-Signature=x", got)
		r := (*reqs)[0]
		assert.Equal(t, "/api/share/download", r.path)
		assert.Empty(t, r.auth)
		assert.Equal(t, map[string]any{"code": "a-b-c-d", "itemId": "itm_3"}, r.body)
	})

	t.Run("empty url", func(t *testing.T) {
		srv, _ := newServer(t, http.StatusOK, nil, `{"url":""}`)
		_, err := New(Opts{BaseURL: srv.URL}).ItemURL(t.Context(), Secret{Code: "a-b-c-d"}, "itm_3")
		require.EqualError(t, err, "share download: empty url")
	})
}

func TestClient_stalled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, "part")
			w.(http.Flusher).Flush()
		}
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	c := New(Opts{BaseURL: srv.URL})
	c.callTimeout, c.idle = 50*time.Millisecond, 50*time.Millisecond

	t.Run("server call", func(t *testing.T) {
		_, err := c.Redeem(t.Context(), Secret{Code: "a-b-c-d"})
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("download", func(t *testing.T) {
		rc, err := c.Open(t.Context(), srv.URL+"/blob", 0)
		require.NoError(t, err)
		defer rc.Close()
		_, err = io.ReadAll(rc)
		require.EqualError(t, err, "no data for 50ms")
	})
}

func TestClient_Open(t *testing.T) {
	var auth string
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if r.URL.Path == "/denied" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "<Error>AccessDenied</Error>")
			return
		}
		_, _ = io.WriteString(w, "file bytes")
	}))
	t.Cleanup(s3.Close)
	c := New(Opts{BaseURL: "http://unused"})

	t.Run("streams", func(t *testing.T) {
		rc, err := c.Open(t.Context(), s3.URL+"/blob?X-Amz-Signature=secret", 0)
		require.NoError(t, err)
		defer rc.Close()
		b, err := io.ReadAll(rc)
		require.NoError(t, err)
		assert.Equal(t, "file bytes", string(b))
		assert.Empty(t, auth)
	})

	t.Run("forbidden", func(t *testing.T) {
		_, err := c.Open(t.Context(), s3.URL+"/denied?X-Amz-Signature=secret", 0)
		require.EqualError(t, err, "open shared file: storage status 403")
	})

	t.Run("plain http storage link", func(t *testing.T) {
		refuse := roundTrip(func(*http.Request) (*http.Response, error) {
			t.Error("a request was sent")
			return nil, io.EOF
		})
		refusing := New(Opts{BaseURL: "http://unused", HTTP: &http.Client{Transport: refuse}})
		_, err := refusing.Open(t.Context(), "http://192.0.2.1/blob?X-Amz-Signature=secret", 0)
		require.EqualError(t, err, "open shared file: the storage link is not https")
	})

	t.Run("transport error has no url", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		addr := ln.Addr().String()
		require.NoError(t, ln.Close())
		_, err = c.Open(t.Context(), "http://"+addr+"/bucket/key?X-Amz-Signature=secret", 0)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "X-Amz")
		assert.NotContains(t, err.Error(), "/bucket/key")
	})
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newSizedStorage(t *testing.T) (srv *httptest.Server, gz []byte) {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, err := io.WriteString(zw, strings.Repeat("a", 4096))
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	gz = buf.Bytes()

	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	return srv, gz
}

func TestClient_Open_encoding(t *testing.T) {
	s3, gz := newSizedStorage(t)
	c := New(Opts{BaseURL: "http://unused"})

	rc, err := c.Open(t.Context(), s3.URL+"/gzip", int64(len(gz)))
	require.NoError(t, err)
	defer rc.Close()
	got, err := io.ReadAll(rc)
	require.NoError(t, err)
	assert.Equal(t, gz, got)
}

func TestClient_Open_size(t *testing.T) {
	s3, _ := newSizedStorage(t)
	c := New(Opts{BaseURL: "http://unused"})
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
			rc, err := c.Open(t.Context(), s3.URL+tt.path, tt.size)
			if tt.openErr {
				require.ErrorIs(t, err, agentapi.ErrTooLarge)
				assert.Nil(t, rc)
				return
			}
			require.NoError(t, err)
			defer rc.Close()

			got, err := io.ReadAll(rc)
			if tt.readErr {
				require.ErrorIs(t, err, agentapi.ErrTooLarge)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.want, string(got))
		})
	}
}
