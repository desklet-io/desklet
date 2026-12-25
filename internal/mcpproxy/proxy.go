package mcpproxy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/desklet-io/desklet/internal/credentials"
)

const (
	codeClientClosing = -32003
	codeServerClosing = -32004
	codeRejected      = -32005
)

const (
	signInText        = `Desklet sign-in expired or was revoked. Ask the user to run "desklet login" in a terminal, then retry.`
	serverChangedText = `Desklet sign-in moved to another server. Ask the user to restart the Desklet MCP server in their client.`
)

type Opts struct {
	Endpoint   string
	HTTPClient *http.Client
	Auth       auth.OAuthHandler
	Version    string
	Logger     *slog.Logger
}

type Proxy struct {
	opts Opts

	mu sync.Mutex
	up *upstream
}

type upstream struct {
	session *mcp.ClientSession
	dead    chan struct{}
	once    sync.Once
}

func (u *upstream) markDead() {
	u.once.Do(func() { close(u.dead) })
}

func New(opts Opts) *Proxy {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	opts.HTTPClient = limitClient(opts.HTTPClient)
	return &Proxy{opts: opts}
}

func (p *Proxy) Run(ctx context.Context, local mcp.Transport) error {
	up, err := p.connect(ctx)
	if err != nil {
		return err
	}

	p.mu.Lock()
	p.up = up
	p.mu.Unlock()
	defer p.close()

	server := mcp.NewServer(&mcp.Implementation{Name: "desklet", Title: "Desklet", Version: p.opts.Version},
		&mcp.ServerOptions{
			Instructions: up.session.InitializeResult().Instructions,
			Logger:       p.opts.Logger,
			Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
		})

	for tool, err := range up.session.Tools(ctx, nil) {
		if err != nil {
			return fmt.Errorf("list the tools of %s: %w", p.opts.Endpoint, err)
		}
		p.addTool(server, tool)
	}

	return server.Run(ctx, local)
}

func (p *Proxy) connect(ctx context.Context) (*upstream, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "desklet-cli", Version: p.opts.Version},
		&mcp.ClientOptions{Logger: p.opts.Logger})

	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             p.opts.Endpoint,
		HTTPClient:           p.opts.HTTPClient,
		OAuthHandler:         p.opts.Auth,
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("cannot reach %s: %w", p.opts.Endpoint, err)
	}

	up := &upstream{session: session, dead: make(chan struct{})}
	go func() {
		_ = session.Wait()
		up.markDead()
	}()
	return up, nil
}

func (p *Proxy) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	_ = p.up.session.Close()
}

// AddTool panics on a schema it rejects; one bad remote tool must not take the others down.
func (p *Proxy) addTool(server *mcp.Server, tool *mcp.Tool) {
	defer func() {
		if r := recover(); r != nil {
			p.opts.Logger.Warn("skip remote tool", "tool", tool.Name, "reason", fmt.Sprint(r))
		}
	}()
	server.AddTool(tool, p.forward)
}

func (p *Proxy) forward(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	session, err := p.session(ctx)
	if err != nil {
		return mapError(ctx, err)
	}

	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: req.Params.Name, Arguments: req.Params.Arguments})
	if err != nil {
		if ctx.Err() == nil && connectionFailed(err) {
			p.drop(session)
		}
		return mapError(ctx, err)
	}
	return res, nil
}

// Wait returns only after the SDK's reader exits, so a call arriving before that would reuse the failed session.
func (p *Proxy) drop(session *mcp.ClientSession) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.up.session == session {
		p.up.markDead()
	}
}

func (p *Proxy) session(ctx context.Context) (*mcp.ClientSession, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	select {
	case <-p.up.dead:
	default:
		return p.up.session, nil
	}

	up, err := p.connect(ctx)
	if err != nil {
		return nil, err
	}
	_ = p.up.session.Close()
	p.up = up
	return up.session, nil
}

func mapError(ctx context.Context, err error) (*mcp.CallToolResult, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	var rpcErr *jsonrpc.Error
	if errors.As(err, &rpcErr) && !isLocal(rpcErr) {
		return nil, rpcErr
	}

	if errors.Is(err, credentials.ErrNotLoggedIn) || errors.Is(err, credentials.ErrLoginRequired) {
		return errorResult(signInText), nil
	}
	if errors.Is(err, credentials.ErrNotWritable) {
		return errorResult("Desklet cannot save its refreshed sign-in: " + err.Error() +
			". Ask the user to allow writes to that folder."), nil
	}
	if errors.Is(err, credentials.ErrServerChanged) {
		return errorResult(serverChangedText), nil
	}
	return errorResult(fmt.Sprintf("Desklet request failed: %v. Retry in a moment.", err)), nil
}

func connectionFailed(err error) bool {
	if errors.Is(err, mcp.ErrConnectionClosed) {
		return true
	}
	var rpcErr *jsonrpc.Error
	return !errors.As(err, &rpcErr)
}

// The SDK reports its own transport and closing failures as these JSON-RPC codes; they never came from the remote.
func isLocal(err *jsonrpc.Error) bool {
	switch err.Code {
	case codeClientClosing, codeServerClosing, codeRejected:
		return true
	}
	return false
}

func errorResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}
