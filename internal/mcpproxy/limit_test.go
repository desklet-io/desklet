package mcpproxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLimitTransport_RoundTrip(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		contentType string
		size        int
		wantErr     bool
	}{
		{name: "JSON under the cap", contentType: "application/json", size: maxResponseBody},
		{name: "JSON over the cap", contentType: "application/json", size: maxResponseBody + 1, wantErr: true},
		{name: "SSE over the cap", contentType: "text/event-stream; charset=utf-8", size: maxResponseBody + 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tt.contentType)
				_, _ = io.Copy(w, io.LimitReader(strings.NewReader(strings.Repeat("x", tt.size)), int64(tt.size)))
			}))
			t.Cleanup(srv.Close)

			resp, err := limitClient(&http.Client{}).Get(srv.URL)
			require.NoError(t, err)
			defer resp.Body.Close()

			n, err := io.Copy(io.Discard, resp.Body)
			if tt.wantErr {
				require.ErrorContains(t, err, "response larger than")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, int64(tt.size), n)
		})
	}
}
