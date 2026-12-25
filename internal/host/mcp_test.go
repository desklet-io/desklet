package host

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/desklet-io/desklet/internal/fakedesklet"
)

type mcpCall struct {
	Tool string
	Run  string
	Args string
}

type deskMCP struct {
	srv func() *fakedesklet.Server

	mu    sync.Mutex
	calls []mcpCall
}

func (d *deskMCP) handler() http.Handler {
	server := mcp.NewServer(&mcp.Implementation{Name: "desk"}, nil)
	schema := json.RawMessage(`{"type":"object"}`)

	server.AddTool(&mcp.Tool{Name: "put_item", InputSchema: schema},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			d.record("put_item", req)
			return text("put"), nil
		})
	server.AddTool(&mcp.Tool{Name: "post_message", InputSchema: schema},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			run := d.record("post_message", req)
			var args struct {
				Kind string `json:"kind"`
			}
			_ = json.Unmarshal(req.Params.Arguments, &args)
			if args.Kind == "question" {
				d.srv().QuestionPending(run)
			}
			return text("posted"), nil
		})

	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
}

func (d *deskMCP) record(tool string, req *mcp.CallToolRequest) string {
	var run string
	if req.Extra != nil {
		run = req.Extra.Header.Get(fakedesklet.RunHeader)
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, mcpCall{Tool: tool, Run: run, Args: string(req.Params.Arguments)})
	return run
}

func (d *deskMCP) Calls() []mcpCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]mcpCall(nil), d.calls...)
}

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}
