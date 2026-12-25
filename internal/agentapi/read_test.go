package agentapi

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const sampleItemJSON = `{"id":"itm_1","deskId":"dsk_1","kind":"note","title":"t","body":"b","url":null,"file":null,
"pinned":false,"color":"","author":{"type":"agent","id":"agt_1","name":"Desklet CLI"},"editedBy":null,"editedAt":null,
"versionOf":null,"version":1,"uploadStatus":"complete","doneAt":null,"inReplyTo":null,
"createdAt":"2026-09-28T10:00:00Z","updatedAt":"2026-09-28T10:00:00Z"}`

func sampleItem() Item {
	ts := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	agentID := "agt_1"
	return Item{
		ID: "itm_1", DeskID: "dsk_1", Kind: "note", Title: "t", Body: "b",
		Author:  Author{Type: "agent", ID: &agentID, Name: "Desklet CLI"},
		Version: 1, UploadStatus: "complete", CreatedAt: ts, UpdatedAt: ts,
	}
}

func TestClient_readEndpoints(t *testing.T) {
	since := time.Date(2026, 9, 1, 12, 30, 0, 0, time.FixedZone("", 2*3600))
	openCount := 3
	cursor := "cur_2"

	tests := []struct {
		name      string
		call      func(ctx context.Context, c *Client) (any, error)
		wantPath  string
		wantQuery string
		resp      string
		want      any
	}{
		{
			name:     "desks",
			call:     func(ctx context.Context, c *Client) (any, error) { return c.Desks(ctx) },
			wantPath: "/api/agent/v1/desks",
			resp: `{"mode":"append","desks":[{"id":"dsk_1","name":"Inbox","position":0,"inbox":true,"openCount":3,
"createdAt":"2026-09-28T10:00:00Z","updatedAt":"2026-09-28T10:00:00Z"}]}`,
			want: DeskList{Mode: "append", Desks: []Desk{{
				ID: "dsk_1", Name: "Inbox", Inbox: true, OpenCount: &openCount,
				CreatedAt: time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC),
				UpdatedAt: time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC),
			}}},
		},
		{
			name: "list items with every param",
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.ListItems(ctx, "dsk_1", ListParams{Since: &since, Kind: "file", Done: "include", Cursor: "cur_1",
					Limit: 10})
			},
			wantPath:  "/api/agent/v1/desks/dsk_1/items",
			wantQuery: "cursor=cur_1&done=include&kind=file&limit=10&since=2026-09-01T12%3A30%3A00%2B02%3A00",
			resp:      `{"items":[` + sampleItemJSON + `],"nextCursor":"cur_2"}`,
			want:      ItemPage{Items: []Item{sampleItem()}, NextCursor: &cursor},
		},
		{
			name: "list items escapes the desk id",
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.ListItems(ctx, "a/b?c", ListParams{})
			},
			wantPath: "/api/agent/v1/desks/a%2Fb%3Fc/items",
			resp:     `{"items":[],"nextCursor":null}`,
			want:     ItemPage{Items: []Item{}},
		},
		{
			name:     "get item",
			call:     func(ctx context.Context, c *Client) (any, error) { return c.GetItem(ctx, "itm_1") },
			wantPath: "/api/agent/v1/items/itm_1",
			resp:     sampleItemJSON,
			want:     sampleItem(),
		},
		{
			name:     "get item escapes the id",
			call:     func(ctx context.Context, c *Client) (any, error) { return c.GetItem(ctx, "../desks") },
			wantPath: "/api/agent/v1/items/..%2Fdesks",
			resp:     sampleItemJSON,
			want:     sampleItem(),
		},
		{
			name: "search with repeated desks",
			call: func(ctx context.Context, c *Client) (any, error) {
				return c.Search(ctx, SearchParams{Q: "red car", Desks: []string{"dsk_1", "dsk_2"}, Kind: "image",
					Limit: 5})
			},
			wantPath:  "/api/agent/v1/search",
			wantQuery: "desk=dsk_1&desk=dsk_2&kind=image&limit=5&q=red+car",
			resp:      `{"items":[` + sampleItemJSON + `]}`,
			want:      []Item{sampleItem()},
		},
		{
			name:      "search with query only",
			call:      func(ctx context.Context, c *Client) (any, error) { return c.Search(ctx, SearchParams{Q: "x"}) },
			wantPath:  "/api/agent/v1/search",
			wantQuery: "q=x",
			resp:      `{"items":[]}`,
			want:      []Item{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestClient(t, staticTokens(), func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, tt.wantPath, r.URL.EscapedPath())
				assert.Equal(t, tt.wantQuery, r.URL.RawQuery)
				writeJSON(w, http.StatusOK, tt.resp)
			})
			got, err := tt.call(t.Context(), c)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
