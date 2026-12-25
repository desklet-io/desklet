package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/agentapi"
	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/httpx"
)

func TestPrinter_printJSON(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	p := printer{out: &out, json: true}
	require.NoError(t, p.printJSON(map[string]any{"items": []string{"a & <b>"}}))
	assert.Equal(t, "{\n  \"schemaVersion\": 1,\n  \"items\": [\n    \"a & <b>\"\n  ]\n}\n", out.String(),
		"scripts read the version before the payload")

	out.Reset()
	require.NoError(t, p.printJSON("a\u009bb"))
	assert.Equal(t, `"a\u009bb"`+"\n", out.String())
	assert.NotContains(t, out.String(), "\xc2\x9b")
	var back string
	require.NoError(t, json.Unmarshal(out.Bytes(), &back))
	assert.Equal(t, "a\u009bb", back)
}

func TestPrinter_table(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	p := printer{out: &out}
	require.NoError(t, p.table([]string{"ID", "NAME"}, [][]string{
		{"dsk_1", "Inbox"},
		{"dsk_22", "evil\x1b[2J\tname\nline"},
	}))
	assert.Equal(t, "ID      NAME\ndsk_1   Inbox\ndsk_22  evil[2J name line\n", out.String())
}

func TestClean(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{in: "\x1b[2Jtitle\x00\x07\n\tok\x7f\u009b", want: "[2Jtitle\n\tok"},
		{in: "a\u202eb", want: "ab"},
		{in: "a\u2060b\ufeff", want: "ab"},
		{in: "x\U000E0041y", want: "xy"},
		{in: "👩\u200d💻", want: "👩\u200d💻"},
	}
	for _, tc := range tests {
		assert.Equal(t, tc.want, clean(tc.in), "%q", tc.in)
	}
}

func TestCleanWriter_Write(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		writes []string
		want   string
	}{
		{name: "terminal sequences", writes: []string{"a\x1b]52;c;eA==\x07b\x1b[2Jc"}, want: "a]52;c;eA==b[2Jc"},
		{name: "newline and tab kept, carriage return dropped", writes: []string{"a\tb\r\nc\n"}, want: "a\tb\nc\n"},
		{name: "C1 control", writes: []string{"a\u009bb"}, want: "ab"},
		{name: "a rune split across writes", writes: []string{"\xc3", "\xa9"}, want: "é"},
		{name: "an invalid byte", writes: []string{"a\xffb"}, want: "a\ufffdb"},
		{name: "an incomplete rune at the end", writes: []string{"a\xe2\x9c"}, want: "a\ufffd\ufffd"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			w := &cleanWriter{w: &out}
			for _, s := range tc.writes {
				n, err := w.Write([]byte(s))
				require.NoError(t, err)
				assert.Equal(t, len(s), n)
			}
			require.NoError(t, w.Flush())
			assert.Equal(t, tc.want, out.String())
		})
	}
}

func TestEscapeC1(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{in: "a\u0080b\u009fc", want: `a\u0080b\u009fc`},
		{in: "é\u009bé", want: `é\u009bé`},
		{in: "\u00a0", want: "\u00a0"},
	}
	for _, tc := range tests {
		assert.Equal(t, tc.want, string(escapeC1([]byte(tc.in))), "%q", tc.in)
	}
}

func TestRenderError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		err       error
		wantHuman string
		wantJSON  string
	}{
		{
			name:      "not logged in",
			err:       fmt.Errorf("load: %w", credentials.ErrNotLoggedIn),
			wantHuman: "error: not logged in\nhint: run `desklet login`\n",
			wantJSON:  `{"schemaVersion":1,"error":{"message":"not logged in","hint":"run ` + "`desklet login`" + `"}}`,
		},
		{
			name:      "login required",
			err:       fmt.Errorf("list desks: %w", credentials.ErrLoginRequired),
			wantHuman: "error: the connection was revoked or expired\nhint: run `desklet login`\n",
			wantJSON: `{"schemaVersion":1,"error":` +
				`{"message":"the connection was revoked or expired","hint":"run ` + "`desklet login`" + `"}}`,
		},
		{
			name:      "401 after refresh",
			err:       &agentapi.APIError{Status: 401, Code: 9, Message: "invalid token"},
			wantHuman: "error: the connection was revoked or expired\nhint: run `desklet login`\n",
			wantJSON: `{"schemaVersion":1,"error":{"message":"the connection was revoked or expired","status":401,"code":9,` +
				`"hint":"run ` + "`desklet login`" + `"}}`,
		},
		{
			name: "read mode",
			err:  fmt.Errorf("create item: %w", &agentapi.APIError{Status: 403, Code: 16, Message: "read-only connection"}),
			wantHuman: "error: read-only connection\n" +
				"hint: this connection can only read: run `desklet login` again and choose Read & add\n",
			wantJSON: `{"schemaVersion":1,"error":{"message":"read-only connection","status":403,"code":16,` +
				`"hint":"this connection can only read: run ` + "`desklet login`" + ` again and choose Read & add"}}`,
		},
		{
			name:      "read-only account",
			err:       &agentapi.APIError{Status: 402, Code: 13, Message: "subscription expired"},
			wantHuman: "error: subscription expired\nhint: the account is read-only until the subscription is renewed\n",
			wantJSON: `{"schemaVersion":1,"error":{"message":"subscription expired","status":402,"code":13,` +
				`"hint":"the account is read-only until the subscription is renewed"}}`,
		},
		{
			name:      "limit",
			err:       &agentapi.APIError{Status: 403, Code: 11, Message: "limit reached", Limit: "items", Max: 500},
			wantHuman: "error: limit reached (items limit: 500)\n",
			wantJSON:  `{"schemaVersion":1,"error":{"message":"limit reached (items limit: 500)","status":403,"code":11}}`,
		},
		{
			name:      "rate limited",
			err:       &agentapi.APIError{Status: 429, Code: 6, Message: "too many", RetryAfter: 1500 * time.Millisecond},
			wantHuman: "error: rate limited\nhint: retry after 2 s\n",
			wantJSON:  `{"schemaVersion":1,"error":{"message":"rate limited","status":429,"code":6,"hint":"retry after 2 s"}}`,
		},
		{
			name:      "not found",
			err:       &agentapi.APIError{Status: 404, Code: 3, Message: "item not found"},
			wantHuman: "error: item not found\nhint: check the id with `desklet ls` / `desklet desks`\n",
			wantJSON: `{"schemaVersion":1,"error":{"message":"item not found","status":404,"code":3,` +
				`"hint":"check the id with ` + "`desklet ls` / `desklet desks`" + `"}}`,
		},
		{
			name: "server mismatch",
			err:  &serverMismatchError{loggedIn: "http://localhost", wanted: "https://desklet.io"},
			wantHuman: "error: logged in to http://localhost, not https://desklet.io\n" +
				"hint: run `desklet login --server=https://desklet.io`\n",
			wantJSON: `{"schemaVersion":1,"error":{"message":"logged in to http://localhost, not https://desklet.io",` +
				`"hint":"run ` + "`desklet login --server=https://desklet.io`" + `"}}`,
		},
		{
			name:      "existing file has no overwrite hint for agents",
			err:       fmt.Errorf("get: %w", &existsError{"/x/a.pdf"}),
			wantHuman: "error: /x/a.pdf already exists\nhint: use --force to overwrite\n",
			wantJSON:  `{"schemaVersion":1,"error":{"message":"/x/a.pdf already exists"}}`,
		},
		{
			name:      "internal error keeps code 0",
			err:       &agentapi.APIError{Status: 503, Code: 0, Message: "unavailable"},
			wantHuman: "error: unavailable\n",
			wantJSON:  `{"schemaVersion":1,"error":{"message":"unavailable","status":503,"code":0}}`,
		},
		{
			name:      "plain",
			err:       errors.New("boom\x1b[2J"),
			wantHuman: "error: boom[2J\n",
			wantJSON:  `{"schemaVersion":1,"error":{"message":"boom\u001b[2J"}}`,
		},
		{
			name:      "C1 from the server",
			err:       &agentapi.APIError{Status: 400, Code: 1, Message: "bad\u009b2Jinput"},
			wantHuman: "error: bad2Jinput\n",
			wantJSON:  `{"schemaVersion":1,"error":{"message":"bad\u009b2Jinput","status":400,"code":1}}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out, human, js bytes.Buffer
			renderError(printer{out: &out, err: &human}, tc.err)
			renderError(printer{out: &out, err: &js, json: true}, tc.err)
			assert.Empty(t, out.String())
			assert.Equal(t, tc.wantHuman, human.String())
			assert.JSONEq(t, tc.wantJSON, js.String())
			assert.NotContains(t, js.String(), `\u0026`)
			assert.NotContains(t, js.String(), "\xc2\x9b")
		})
	}
}

func TestDescribeError_network(t *testing.T) {
	t.Parallel()
	const (
		caHint  = "the server's certificate is not trusted: add its CA to the system's trust store (on Linux, SSL_CERT_FILE also works)"
		netHint = "check the network and the proxy (HTTPS_PROXY); an agent's sandbox must allow desklet to connect"
	)

	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	refused := getError(t, http.DefaultClient, closed.URL)

	tlsSrv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(tlsSrv.Close)
	untrusted := getError(t, http.DefaultClient, tlsSrv.URL)

	canceled := httpx.StripURL(&url.Error{Op: "Get", URL: "http://127.0.0.1/", Err: &net.OpError{
		Op: "dial", Net: "tcp", Err: context.Canceled,
	}})

	signed := getError(t, Common{}.HTTPClient(), closed.URL+"/b/key?X-Amz-Signature=secret")
	unreachable := &reachError{origin: "https://desklet.invalid", err: &net.OpError{
		Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "desklet.invalid", IsNotFound: true},
	}}
	slow := &reachError{origin: "https://desklet.io", err: context.DeadlineExceeded}
	shrunk := &reachError{origin: "https://files.example", err: errors.New("http: ContentLength=10 with Body length 5")}

	tests := []struct {
		name string
		err  error
		hint string
		msg  string
	}{
		{name: "connection refused", err: fmt.Errorf("list desks: %w", httpx.StripURL(refused)), hint: netHint},
		{name: "unknown authority", err: fmt.Errorf("list desks: %w", httpx.StripURL(untrusted)), hint: caHint},
		{name: "canceled dial", err: canceled},
		{name: "a signed link never shows", err: fmt.Errorf("download: %w", httpx.StripURL(signed)), hint: netHint,
			msg: "cannot reach " + closed.URL + ": connection refused"},
		{name: "an unknown host", err: fmt.Errorf("list desks: %w", unreachable), hint: netHint,
			msg: "cannot reach https://desklet.invalid: no such host"},
		{name: "a timeout", err: fmt.Errorf("list desks: %w", slow), msg: "cannot reach https://desklet.io: timed out"},
		{name: "a failed request is not a network failure", err: fmt.Errorf("upload: %w", shrunk),
			msg: "request to https://files.example failed: http: ContentLength=10 with Body length 5"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Error(t, tc.err)
			v := describeError(tc.err)
			assert.Equal(t, tc.hint, v.Hint)
			if tc.msg == "" {
				tc.msg = tc.err.Error()
			}
			assert.Equal(t, tc.msg, v.Message)
			assert.NotContains(t, v.Message, "secret")
		})
	}
}

func getError(t *testing.T, client *http.Client, u string) error {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, u, http.NoBody)
	require.NoError(t, err)

	resp, err := client.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	return err
}

func TestRun_networkError(t *testing.T) {
	t.Parallel()
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	dir := t.TempDir()
	require.NoError(t, credentials.NewStore(dir).Save(credentials.Credentials{
		Server: closed.URL, AccessToken: "a", RefreshToken: "r", ExpiresAt: time.Now().Add(time.Hour),
	}))
	c := Common{
		Ctx: t.Context(), Stdin: strings.NewReader(""), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{},
		Version: "test", seams: seams{pollWait: func(context.Context, time.Duration) error { return nil }},
	}

	assert.Equal(t, 1, run(&c, []string{"--config-dir", dir, "desks"}))
	assert.Empty(t, stdout(c))
	assert.True(t, strings.HasPrefix(stderr(c), "error: cannot reach "+closed.URL+": connection refused\n"+
		"hint: check the network and the proxy (HTTPS_PROXY)"), stderr(c))
}
