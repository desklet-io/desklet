package agentapi

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClient_writeEndpoints(t *testing.T) {
	itemID, taskID := "itm_1", "tsk_1"

	tests := []struct {
		name     string
		call     func(ctx context.Context, c *Client) (any, error)
		wantPath string
		wantBody string
		status   int
		resp     string
		want     any
	}{
		{
			name: "note without desk",
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.CreateItem(ctx, CreateItemReq{Kind: "note", Title: "t", Body: "b"})
			},
			wantPath: "/api/agent/v1/items",
			wantBody: `{"kind":"note","title":"t","body":"b"}`,
			status:   http.StatusCreated,
			resp:     sampleItemJSON,
			want:     sampleItem(),
		},
		{
			name: "link version with desk and reply",
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.CreateItem(ctx, CreateItemReq{DeskID: "dsk_1", Kind: "link", URL: "https://example.com/a?b=1",
					VersionOf: "itm_0", InReplyTo: "itm_9"})
			},
			wantPath: "/api/agent/v1/items",
			wantBody: `{"deskId":"dsk_1","kind":"link","url":"https://example.com/a?b=1","versionOf":"itm_0","inReplyTo":"itm_9"}`,
			status:   http.StatusCreated,
			resp:     sampleItemJSON,
			want:     sampleItem(),
		},
		{
			name: "status with task",
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.SetStatus(ctx, StatusReq{State: "working", Text: "on it", TaskID: "tsk_1"})
			},
			wantPath: "/api/agent/v1/status",
			wantBody: `{"state":"working","text":"on it","taskId":"tsk_1"}`,
			status:   http.StatusOK,
			resp: `{"status":{"state":"working","text":"on it","itemId":"itm_1","taskId":"tsk_1",
"at":"2026-09-28T10:00:00Z"}}`,
			want: Status{State: "working", Text: "on it", ItemID: &itemID, TaskID: &taskID,
				At: time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestClient(t, staticTokens(), func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, tt.wantPath, r.URL.EscapedPath())
				assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
				assert.NotEmpty(t, r.Header.Get("Idempotency-Key"))
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.JSONEq(t, tt.wantBody, string(body))
				writeJSON(w, tt.status, tt.resp)
			})
			got, err := tt.call(t.Context(), c)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
