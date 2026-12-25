package mcptest

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/fakedesklet"
)

const (
	ToolEcho  = "echo"
	ToolImage = "get_image"
	ToolFail  = "fail"
	ToolStats = "desk_stats"

	Instructions = "Desklet is the user's shared desk. Read what they put there, put results back."
	FailText     = "the desk is gone"
	ImageMIME    = "image/png"
)

var ImagePNG, _ = base64.StdEncoding.DecodeString(
	"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")

type Remote struct {
	t    testing.TB
	fake *fakedesklet.Server

	mu       sync.Mutex
	listed   []*mcp.Tool
	hold     *hold
	failList bool
}

type hold struct {
	started, canceled chan struct{}
}

func NewRemote(t testing.TB) *Remote {
	t.Helper()
	r := &Remote{t: t}

	var mcpHandler http.Handler
	r.fake = fakedesklet.New(t, fakedesklet.Opts{
		MCP: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { mcpHandler.ServeHTTP(w, req) }),
	})

	server := r.newServer()
	streamable := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, PropagateRequestCancellation: true})
	mcpHandler = auth.RequireBearerToken(r.verify, &auth.RequireBearerTokenOptions{
		ResourceMetadataURL: r.fake.URL() + "/.well-known/oauth-protected-resource/mcp",
	})(streamable)
	return r
}

func (r *Remote) URL() string      { return r.fake.URL() }
func (r *Remote) Endpoint() string { return r.fake.URL() + "/mcp" }

func (r *Remote) ExpireAccess()      { r.fake.ExpireAccess() }
func (r *Remote) RevokeRefresh()     { r.fake.RevokeRefresh() }
func (r *Remote) Down()              { r.fake.Down() }
func (r *Remote) RefreshGrants() int { return r.fake.RefreshGrants() }

func (r *Remote) FailNext(status int) {
	r.FailNextWith(status, "text/plain; charset=utf-8", http.StatusText(status))
}

func (r *Remote) FailNextWith(status int, contentType, body string) {
	r.fake.FailNext(http.MethodPost, "/mcp", status, body, map[string]string{"Content-Type": contentType})
}

// AddTool lists t as is, past the SDK's schema checks; calling it is an unknown tool.
func (r *Remote) AddTool(t *mcp.Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listed = append(r.listed, t)
}

func (r *Remote) FailList() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failList = true
}

// HoldNext makes the next echo call block until its request context ends.
func (r *Remote) HoldNext() (started, canceled <-chan struct{}) {
	h := &hold{started: make(chan struct{}), canceled: make(chan struct{})}
	r.mu.Lock()
	r.hold = h
	r.mu.Unlock()
	return h.started, h.canceled
}

func (r *Remote) MCPRequests() int {
	n := 0
	for _, req := range r.fake.Requests() {
		if req.Method == http.MethodPost && req.Path == "/mcp" {
			n++
		}
	}
	return n
}

func (r *Remote) Credentials(dir string) (access, refresh string) {
	access, refresh = r.fake.IssueTokens(fakedesklet.ModeAppend)
	require.NoError(r.t, credentials.NewStore(dir).Save(credentials.Credentials{
		Server: r.fake.URL(), AccessToken: access, RefreshToken: refresh, ExpiresAt: time.Now().Add(time.Hour),
	}))
	return access, refresh
}

func (r *Remote) verify(_ context.Context, tok string, _ *http.Request) (*auth.TokenInfo, error) {
	if !r.fake.CheckAccess(tok) {
		return nil, fmt.Errorf("unknown access token: %w", auth.ErrInvalidToken)
	}
	return &auth.TokenInfo{Expiration: time.Now().Add(time.Hour)}, nil
}

func (r *Remote) newServer() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "desklet", Title: "Desklet", Version: "test"}, &mcp.ServerOptions{
		Instructions: Instructions,
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})

	s.AddTool(&mcp.Tool{
		Name:        ToolEcho,
		Description: "Returns the arguments as text.",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"text": map[string]any{"type": "string"}},
		},
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		r.mu.Lock()
		h := r.hold
		r.hold = nil
		r.mu.Unlock()
		if h != nil {
			close(h.started)
			<-ctx.Done()
			close(h.canceled)
			return nil, ctx.Err()
		}

		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(req.Params.Arguments)}}}, nil
	})

	s.AddTool(&mcp.Tool{
		Name:        ToolImage,
		Description: "Returns an image.",
		InputSchema: map[string]any{"type": "object"},
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{Data: ImagePNG, MIMEType: ImageMIME}}}, nil
	})

	s.AddTool(&mcp.Tool{
		Name:        ToolFail,
		Description: "Always fails as a tool result.",
		InputSchema: map[string]any{"type": "object"},
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: FailText}}}, nil
	})

	s.AddTool(&mcp.Tool{
		Name:        ToolStats,
		Title:       "Desk stats",
		Description: "Counts the items on a desk.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"desk": map[string]any{"type": "string"}},
			"required":   []any{"desk"},
		},
		OutputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"items": map[string]any{"type": "integer"}},
		},
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{
			Content:           []mcp.Content{&mcp.TextContent{Text: `{"items":3}`}},
			StructuredContent: map[string]any{"items": 3},
		}, nil
	})

	s.AddReceivingMiddleware(r.listExtra)
	return s
}

func (r *Remote) listExtra(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		r.mu.Lock()
		failList := r.failList
		r.mu.Unlock()
		if failList && method == "tools/list" {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "tools are unavailable"}
		}

		res, err := next(ctx, method, req)
		list, ok := res.(*mcp.ListToolsResult)
		if err != nil || !ok {
			return res, err
		}

		r.mu.Lock()
		list.Tools = append(slices.Clone(list.Tools), r.listed...)
		r.mu.Unlock()
		return list, nil
	}
}
