package acp

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConn_Initialize(t *testing.T) {
	p := newPeer(t, newRecorder(), nil)
	ctx := context.Background()

	initc := make(chan InitializeResult, 1)
	go func() {
		res, err := p.conn.Initialize(ctx, Implementation{Name: "desklet", Title: "Desklet", Version: "1.2.3"})
		assert.NoError(t, err)
		initc <- res
	}()
	assert.Equal(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{},`+
		`"clientInfo":{"name":"desklet","title":"Desklet","version":"1.2.3"}}}`, p.next(t))
	p.send(t, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true,`+
		`"mcpCapabilities":{"http":true},"sessionCapabilities":{"resume":{}}},"authMethods":[]}}`)

	res := <-initc
	assert.Equal(t, 1, res.ProtocolVersion)
	assert.True(t, res.AgentCapabilities.LoadSession)
	assert.True(t, res.AgentCapabilities.MCPCapabilities.HTTP)
	assert.NotNil(t, res.AgentCapabilities.SessionCapabilities.Resume)
	assert.Nil(t, res.AgentCapabilities.SessionCapabilities.Close)

	sessc := make(chan Session, 1)
	go func() {
		s, err := p.conn.NewSession(ctx, "/work", []MCPServer{{Type: "http", Name: "desklet", URL: "http://127.0.0.1:9/mcp/x"}})
		assert.NoError(t, err)
		sessc <- s
	}()
	assert.Equal(t, `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/work","mcpServers":[{"type":"http",`+
		`"name":"desklet","url":"http://127.0.0.1:9/mcp/x","headers":[]}]}}`, p.next(t))
	p.send(t, `{"jsonrpc":"2.0","id":2,"result":{"sessionId":"sess_1","configOptions":[{"id":"mode","name":"Mode",`+
		`"category":"mode","type":"select","currentValue":"default","options":[{"value":"default","name":"Default"}]}]}}`)

	s := <-sessc
	assert.Equal(t, "sess_1", s.SessionID)
	require.Len(t, s.ConfigOptions, 1)
	assert.Equal(t, "mode", s.ConfigOptions[0].Category)
}

func TestConn_Prompt(t *testing.T) {
	tests := []struct {
		name   string
		answer string
		want   StopReason
		auth   bool
	}{
		{name: "end turn", answer: `"result":{"stopReason":"end_turn"}`, want: StopEndTurn},
		{name: "auth required", answer: `"error":{"code":-32000,"message":"Authentication required"}`, auth: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := newPeer(t, newRecorder(), nil)

			type result struct {
				reason StopReason
				err    error
			}
			out := make(chan result, 1)
			go func() {
				reason, err := p.conn.Prompt(context.Background(), "s", "hello")
				out <- result{reason, err}
			}()
			assert.Equal(t, `{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"sessionId":"s",`+
				`"prompt":[{"type":"text","text":"hello"}]}}`, p.next(t))
			p.send(t, `{"jsonrpc":"2.0","id":1,`+tt.answer+`}`)

			res := <-out
			assert.Equal(t, tt.want, res.reason)
			assert.Equal(t, tt.auth, IsAuthRequired(res.err))
			if !tt.auth {
				assert.NoError(t, res.err)
			}
		})
	}
}

func TestConn_Cancel(t *testing.T) {
	p := newPeer(t, newRecorder(), nil)

	require.NoError(t, p.conn.Cancel("s"))
	assert.Equal(t, `{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"s"}}`, p.next(t))
}
