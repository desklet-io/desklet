package mcpproxy

import (
	"fmt"
	"io"
	"mime"
	"net/http"
)

const maxResponseBody = 16 << 20

type limitTransport struct {
	base http.RoundTripper
}

// SSE streams stay open for the whole session; the SDK caps each event there instead.
func (t *limitTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}

	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mediaType != "text/event-stream" {
		resp.Body = &limitReader{body: resp.Body, left: maxResponseBody}
	}
	return resp, nil
}

type limitReader struct {
	body io.ReadCloser
	left int64
}

func (r *limitReader) Read(p []byte) (int, error) {
	if int64(len(p)) > r.left+1 {
		p = p[:r.left+1]
	}

	n, err := r.body.Read(p)
	if int64(n) > r.left {
		r.left = 0
		return 0, fmt.Errorf("response larger than %d bytes", maxResponseBody)
	}
	r.left -= int64(n)
	return n, err
}

func (r *limitReader) Close() error {
	return r.body.Close()
}

func limitClient(c *http.Client) *http.Client {
	base := c.Transport
	if base == nil {
		base = http.DefaultTransport
	}

	limited := *c
	limited.Transport = &limitTransport{base: base}
	return &limited
}
