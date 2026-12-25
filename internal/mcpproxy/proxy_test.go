package mcpproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/mcpproxy/mcptest"
)

const reconnectRequests = 1

func newProxy(r *mcptest.Remote, dir string) *Proxy {
	return New(Opts{
		Endpoint:   r.Endpoint(),
		HTTPClient: &http.Client{},
		Auth:       handlerFor(r.URL(), r.URL(), dir),
		Version:    "test",
	})
}

func startAgent(t *testing.T, r *mcptest.Remote, dir, protocol string) *mcp.ClientSession {
	t.Helper()
	return startAgentWith(t, newProxy(r, dir), protocol)
}

func startAgentWith(t *testing.T, p *Proxy, protocol string) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	serverT, clientT := mcp.NewInMemoryTransports()

	connCtx, stopConn := context.WithTimeout(t.Context(), 10*time.Second)
	defer stopConn()
	errc := make(chan error, 1)
	go func() {
		errc <- p.Run(ctx, serverT)
		stopConn()
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "test"}, nil)
	session, err := client.Connect(connCtx, clientT, &mcp.ClientSessionOptions{ProtocolVersion: protocol})
	if err != nil {
		cancel()
		require.NoError(t, <-errc, "the proxy failed to start")
		require.NoError(t, err)
	}

	t.Cleanup(func() {
		cancel()
		assert.ErrorIs(t, <-errc, context.Canceled)
		_ = session.Close()
	})
	return session
}

func remoteTools(t *testing.T, r *mcptest.Remote, dir string) []*mcp.Tool {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "direct", Version: "test"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: r.Endpoint(), OAuthHandler: handlerFor(r.URL(), r.URL(), dir), DisableStandaloneSSE: true,
	}, nil)
	require.NoError(t, err)
	defer session.Close()

	return listTools(t, session)
}

func listTools(t *testing.T, session *mcp.ClientSession) []*mcp.Tool {
	t.Helper()
	var tools []*mcp.Tool
	for tool, err := range session.Tools(t.Context(), nil) {
		require.NoError(t, err)
		tools = append(tools, tool)
	}
	return tools
}

func call(t *testing.T, session *mcp.ClientSession, name string, args any) *mcp.CallToolResult {
	t.Helper()
	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err)
	return res
}

func TestProxy_Run(t *testing.T) {
	t.Parallel()
	for _, protocol := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(protocol, func(t *testing.T) {
			t.Parallel()
			r := mcptest.NewRemote(t)
			dir := t.TempDir()
			r.Credentials(dir)
			agent := startAgent(t, r, dir, protocol)

			init := agent.InitializeResult()
			require.NotNil(t, init)
			assert.Equal(t, mcptest.Instructions, init.Instructions)
			assert.Equal(t, "desklet", init.ServerInfo.Name)
			caps, err := json.Marshal(init.Capabilities)
			require.NoError(t, err)
			assert.JSONEq(t, `{"tools":{}}`, string(caps))

			local := listTools(t, agent)
			assert.Len(t, local, 4)
			assert.Equal(t, remoteTools(t, r, dir), local)

			text := call(t, agent, mcptest.ToolEcho, map[string]any{"text": "hi", "n": 2, "tags": []string{"a"}})
			assert.False(t, text.IsError)
			require.Len(t, text.Content, 1)
			assert.JSONEq(t, `{"text":"hi","n":2,"tags":["a"]}`, text.Content[0].(*mcp.TextContent).Text)

			img := call(t, agent, mcptest.ToolImage, map[string]any{})
			require.Len(t, img.Content, 1)
			require.IsType(t, &mcp.ImageContent{}, img.Content[0])
			assert.Equal(t, mcptest.ImagePNG, img.Content[0].(*mcp.ImageContent).Data)
			assert.Equal(t, mcptest.ImageMIME, img.Content[0].(*mcp.ImageContent).MIMEType)

			failed := call(t, agent, mcptest.ToolFail, map[string]any{})
			assert.True(t, failed.IsError)
			require.Len(t, failed.Content, 1)
			assert.Equal(t, mcptest.FailText, failed.Content[0].(*mcp.TextContent).Text)

			stats := call(t, agent, mcptest.ToolStats, map[string]any{"desk": "dsk_1"})
			assert.False(t, stats.IsError)
			assert.Equal(t, map[string]any{"items": float64(3)}, stats.StructuredContent)
			require.Len(t, stats.Content, 1)
			assert.JSONEq(t, `{"items":3}`, stats.Content[0].(*mcp.TextContent).Text)
		})
	}
}

func TestProxy_Run_skipsRejectedTool(t *testing.T) {
	t.Parallel()
	r := mcptest.NewRemote(t)
	dir := t.TempDir()
	r.Credentials(dir)
	r.AddTool(&mcp.Tool{Name: "bad_schema", InputSchema: map[string]any{"type": "string"}})
	require.Len(t, remoteTools(t, r, dir), 5, "the remote lists the tool the proxy must skip")

	agent := startAgent(t, r, dir, "")

	tools := listTools(t, agent)
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	assert.ElementsMatch(t, []string{mcptest.ToolEcho, mcptest.ToolImage, mcptest.ToolFail, mcptest.ToolStats}, names)
	assert.False(t, call(t, agent, mcptest.ToolEcho, map[string]any{}).IsError)
}

func TestProxy_Run_startupErrors(t *testing.T) {
	t.Parallel()
	t.Run("not signed in", func(t *testing.T) {
		t.Parallel()
		r := mcptest.NewRemote(t)
		serverT, _ := mcp.NewInMemoryTransports()

		err := newProxy(r, t.TempDir()).Run(t.Context(), serverT)
		require.ErrorIs(t, err, credentials.ErrNotLoggedIn)
		assert.Zero(t, r.MCPRequests())
	})

	t.Run("the remote is down", func(t *testing.T) {
		t.Parallel()
		r := mcptest.NewRemote(t)
		dir := t.TempDir()
		r.Credentials(dir)
		r.Down()
		serverT, _ := mcp.NewInMemoryTransports()

		err := newProxy(r, dir).Run(t.Context(), serverT)
		require.Error(t, err)
		assert.Contains(t, err.Error(), r.Endpoint())
	})

	t.Run("the remote fails to list its tools", func(t *testing.T) {
		t.Parallel()
		r := mcptest.NewRemote(t)
		dir := t.TempDir()
		r.Credentials(dir)
		r.FailList()
		serverT, _ := mcp.NewInMemoryTransports()

		err := newProxy(r, dir).Run(t.Context(), serverT)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "list the tools of "+r.Endpoint())
	})

	t.Run("the remote lists tools in a body over the cap", func(t *testing.T) {
		t.Parallel()
		r := mcptest.NewRemote(t)
		dir := t.TempDir()
		r.Credentials(dir)
		r.AddTool(&mcp.Tool{
			Name: "huge", Description: strings.Repeat("x", maxResponseBody), InputSchema: map[string]any{"type": "object"},
		})
		serverT, _ := mcp.NewInMemoryTransports()

		err := newProxy(r, dir).Run(t.Context(), serverT)
		require.Error(t, err)
		assert.Contains(t, err.Error(), fmt.Sprintf("response larger than %d bytes", maxResponseBody))
	})
}

func assertText(t *testing.T, res *mcp.CallToolResult, prefix string) {
	t.Helper()
	assert.True(t, res.IsError)
	require.Len(t, res.Content, 1)
	assert.True(t, strings.HasPrefix(res.Content[0].(*mcp.TextContent).Text, prefix), res.Content[0].(*mcp.TextContent).Text)
}

func TestProxy_forward_upstreamFailures(t *testing.T) {
	t.Parallel()
	t.Run("an expired access token is refreshed and the call succeeds", func(t *testing.T) {
		t.Parallel()
		r := mcptest.NewRemote(t)
		dir := t.TempDir()
		_, refresh := r.Credentials(dir)
		agent := startAgent(t, r, dir, "")

		r.ExpireAccess()
		assert.False(t, call(t, agent, mcptest.ToolEcho, map[string]any{}).IsError)

		assert.Equal(t, 1, r.RefreshGrants())
		stored, err := credentials.NewStore(dir).Load()
		require.NoError(t, err)
		assert.NotEqual(t, refresh, stored.RefreshToken)
	})

	t.Run("a revoked refresh token asks for a sign-in", func(t *testing.T) {
		t.Parallel()
		r := mcptest.NewRemote(t)
		dir := t.TempDir()
		r.Credentials(dir)
		agent := startAgent(t, r, dir, "")

		r.ExpireAccess()
		r.RevokeRefresh()
		assertText(t, call(t, agent, mcptest.ToolEcho, map[string]any{}), signInText)
	})

	t.Run("the token endpoint down during a 401 is a failed request, not a sign-in", func(t *testing.T) {
		t.Parallel()
		r := mcptest.NewRemote(t)
		dir := t.TempDir()
		r.Credentials(dir)
		gone := httptest.NewServer(http.NotFoundHandler())
		gone.Close()
		p := New(Opts{Endpoint: r.Endpoint(), HTTPClient: &http.Client{}, Auth: handlerFor(r.URL(), gone.URL, dir)})
		agent := startAgentWith(t, p, "")

		r.ExpireAccess()
		assertText(t, call(t, agent, mcptest.ToolEcho, map[string]any{}), "Desklet request failed: ")
	})

	t.Run("a JSON-RPC error from the remote keeps its code and data", func(t *testing.T) {
		t.Parallel()
		r := mcptest.NewRemote(t)
		dir := t.TempDir()
		r.Credentials(dir)
		r.AddTool(&mcp.Tool{Name: "delete_item", InputSchema: map[string]any{"type": "object"}})
		agent := startAgent(t, r, dir, "")

		direct := mcp.NewClient(&mcp.Implementation{Name: "direct", Version: "test"}, nil)
		remote, err := direct.Connect(t.Context(), &mcp.StreamableClientTransport{
			Endpoint: r.Endpoint(), OAuthHandler: handlerFor(r.URL(), r.URL(), dir), DisableStandaloneSSE: true,
		}, nil)
		require.NoError(t, err)
		defer remote.Close()
		_, err = remote.CallTool(t.Context(), &mcp.CallToolParams{Name: "delete_item", Arguments: map[string]any{}})
		var want *jsonrpc.Error
		require.ErrorAs(t, err, &want)

		_, err = agent.CallTool(t.Context(), &mcp.CallToolParams{Name: "delete_item", Arguments: map[string]any{}})
		var got *jsonrpc.Error
		require.ErrorAs(t, err, &got)
		assert.Equal(t, want.Code, got.Code)
		assert.Equal(t, want.Message, got.Message)
		assert.JSONEq(t, jsonOf(t, want.Data), jsonOf(t, got.Data))
	})
}

func TestProxy_forward_reconnects(t *testing.T) {
	t.Parallel()
	t.Run("a failed connection is not retried and the next call reconnects", func(t *testing.T) {
		t.Parallel()
		r := mcptest.NewRemote(t)
		dir := t.TempDir()
		r.Credentials(dir)
		agent := startAgent(t, r, dir, "")

		before := r.MCPRequests()
		r.FailNext(http.StatusBadRequest)
		assertText(t, call(t, agent, mcptest.ToolEcho, map[string]any{}), "Desklet request failed: ")
		assert.Equal(t, before+1, r.MCPRequests())

		assert.False(t, call(t, agent, mcptest.ToolEcho, map[string]any{}).IsError)
		assert.Greater(t, r.MCPRequests(), before+2, "the next call opens a new session before calling")
	})

	t.Run("a failed reconnect is a failed request and a later call still works", func(t *testing.T) {
		t.Parallel()
		r := mcptest.NewRemote(t)
		dir := t.TempDir()
		r.Credentials(dir)
		agent := startAgent(t, r, dir, "")

		r.FailNext(http.StatusBadRequest)
		assertText(t, call(t, agent, mcptest.ToolEcho, map[string]any{}), "Desklet request failed: ")

		r.Down()
		assertText(t, call(t, agent, mcptest.ToolEcho, map[string]any{}), "Desklet request failed: ")
		assertText(t, call(t, agent, mcptest.ToolEcho, map[string]any{}), "Desklet request failed: ")
	})

	t.Run("concurrent calls on a dead session share one reconnect", func(t *testing.T) {
		t.Parallel()
		r := mcptest.NewRemote(t)
		dir := t.TempDir()
		r.Credentials(dir)
		agent := startAgent(t, r, dir, "")

		r.FailNext(http.StatusBadRequest)
		assertText(t, call(t, agent, mcptest.ToolEcho, map[string]any{}), "Desklet request failed: ")

		const calls = 5
		before := r.MCPRequests()
		var wg sync.WaitGroup
		for range calls {
			wg.Go(func() {
				res, err := agent.CallTool(t.Context(), &mcp.CallToolParams{Name: mcptest.ToolEcho, Arguments: map[string]any{}})
				if assert.NoError(t, err) {
					assert.False(t, res.IsError)
				}
			})
		}
		wg.Wait()
		assert.Equal(t, before+reconnectRequests+calls, r.MCPRequests())
	})

	t.Run("a canceled call cancels upstream and the next call succeeds", func(t *testing.T) {
		t.Parallel()
		r := mcptest.NewRemote(t)
		dir := t.TempDir()
		r.Credentials(dir)
		agent := startAgent(t, r, dir, "")

		started, canceled := r.HoldNext()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := agent.CallTool(ctx, &mcp.CallToolParams{Name: mcptest.ToolEcho, Arguments: map[string]any{}})
			done <- err
		}()
		<-started
		cancel()

		require.ErrorIs(t, <-done, context.Canceled)
		select {
		case <-canceled:
		case <-time.After(time.Minute):
			t.Fatal("the upstream call was not canceled")
		}
		assert.False(t, call(t, agent, mcptest.ToolEcho, map[string]any{}).IsError)
	})
}

func TestMapError(t *testing.T) {
	t.Parallel()
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	tests := []struct {
		name     string
		ctx      context.Context
		err      error
		wantErr  error
		wantText string
	}{
		{name: "canceled call", ctx: canceled, err: errors.New("boom"), wantErr: context.Canceled},
		{name: "client closing", ctx: t.Context(), err: &jsonrpc.Error{Code: codeClientClosing, Message: "closing"},
			wantText: "Desklet request failed: "},
		{name: "not logged in", ctx: t.Context(), err: fmt.Errorf("token: %w", credentials.ErrNotLoggedIn), wantText: signInText},
		{name: "server changed", ctx: t.Context(), err: fmt.Errorf("token: %w", credentials.ErrServerChanged),
			wantText: serverChangedText},
		{name: "credentials folder not writable", ctx: t.Context(),
			err:      fmt.Errorf("token: %w: /cfg: permission denied", credentials.ErrNotWritable),
			wantText: "Desklet cannot save its refreshed sign-in: token: the credentials folder is not writable: /cfg"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := mapError(tt.ctx, tt.err)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, res)
				return
			}
			require.NoError(t, err)
			assertText(t, res, tt.wantText)
		})
	}
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}
