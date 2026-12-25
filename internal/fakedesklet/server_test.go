package fakedesklet

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServer_MCP(t *testing.T) {
	t.Run("mounted on /mcp for POST, GET and DELETE", func(t *testing.T) {
		var methods []string
		s := New(t, Opts{MCP: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			methods = append(methods, r.Method)
			w.WriteHeader(http.StatusTeapot)
		})})
		for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
			req, err := http.NewRequestWithContext(t.Context(), method, s.URL()+"/mcp", http.NoBody)
			require.NoError(t, err)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			resp.Body.Close()
			assert.Equal(t, http.StatusTeapot, resp.StatusCode, method)
		}
		assert.Equal(t, []string{http.MethodPost, http.MethodGet, http.MethodDelete}, methods)
	})
}

func TestServer_bearer(t *testing.T) {
	s := New(t, Opts{})
	meta := `resource_metadata="` + s.URL() + `/.well-known/oauth-protected-resource"`
	tests := []struct {
		name, token, header string
	}{
		{name: "missing", header: "Bearer " + meta},
		{name: "invalid", token: "at_bogus", header: `Bearer error="invalid_token", ` + meta},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := do(t, s.URL()+APIPrefix+"/desks", tt.token)
			defer resp.Body.Close()
			assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
			assert.Equal(t, tt.header, resp.Header.Get("WWW-Authenticate"))
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.JSONEq(t, `{"message":"invalid token","code":9}`, string(body))
		})
	}
}

func TestServer_Requests(t *testing.T) {
	s := New(t, Opts{})
	access, _ := s.IssueTokens(ModeAppend)
	get(t, s.URL()+APIPrefix+"/desks/"+InboxID+"/items?kind=note&token=secret", access, nil)
	resp := do(t, s.S3URL()+"/obj?X-Amz-Signature=abc", "")
	resp.Body.Close()

	reqs := s.Requests()
	require.Len(t, reqs, 2)
	assert.Equal(t, Request{Method: http.MethodGet, Path: APIPrefix + "/desks/" + InboxID + "/items",
		Query: "kind=note&token=REDACTED", Auth: true}, reqs[0])
	assert.Equal(t, Request{Method: http.MethodGet, Path: "/obj", Query: "X-Amz-Signature=REDACTED", S3: true}, reqs[1])
}

type itemPage struct {
	Items      []map[string]any `json:"items"`
	NextCursor *string          `json:"nextCursor"`
}

func (p itemPage) ids() []string {
	ids := make([]string, 0, len(p.Items))
	for _, it := range p.Items {
		ids = append(ids, it["id"].(string))
	}
	return ids
}

func listPage(t *testing.T, s *Server, access, desk, query string) itemPage {
	t.Helper()
	var page itemPage
	require.Equal(t, http.StatusOK, get(t, s.URL()+APIPrefix+"/desks/"+desk+"/items?"+query, access, &page))
	require.NotNil(t, page.Items)
	return page
}

func postForm(t *testing.T, u string, form url.Values, out any) int {
	t.Helper()
	resp, err := http.Post(u, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	require.NoError(t, err)
	defer resp.Body.Close()
	decode(t, resp, out)
	return resp.StatusCode
}

func get(t *testing.T, u, token string, out any) int {
	t.Helper()
	resp := do(t, u, token)
	defer resp.Body.Close()
	decode(t, resp, out)
	return resp.StatusCode
}

func do(t *testing.T, u, token string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, u, http.NoBody)
	require.NoError(t, err)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(SessionHeader, testSession)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	return resp
}

func decode(t *testing.T, resp *http.Response, out any) {
	t.Helper()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	if out != nil {
		require.NoError(t, json.Unmarshal(body, out), string(body))
	}
}

func postJSON(t *testing.T, u, token, body string, out any) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, u, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	decode(t, resp, out)
	return resp.StatusCode
}

func putObject(t *testing.T, u string, body []byte, auth string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, u, bytes.NewReader(body))
	require.NoError(t, err)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp.StatusCode
}
