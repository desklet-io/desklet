package acp

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDecodeUpdate(t *testing.T) {
	line := 12
	old := "a"
	tests := []struct {
		name string
		raw  string
		want Update
	}{
		{
			name: "message chunk",
			raw:  `{"sessionUpdate":"agent_message_chunk","messageId":"m1","content":{"type":"text","text":"hi"}}`,
			want: MessageChunk{MessageID: "m1", Content: ContentBlock{Type: "text", Text: "hi"}},
		},
		{
			name: "tool call",
			raw: `{"sessionUpdate":"tool_call","toolCallId":"t1","title":"Edit","kind":"edit","status":"pending",` +
				`"locations":[{"path":"/w/a.go","line":12}],"rawInput":{"command":"ls"},` +
				`"content":[{"type":"diff","path":"/w/a.go","oldText":"a","newText":"b"}]}`,
			want: ToolCall{
				ID: "t1", Title: "Edit", Kind: "edit", Status: "pending",
				Locations: []Location{{Path: "/w/a.go", Line: &line}},
				RawInput:  json.RawMessage(`{"command":"ls"}`),
				Content:   []ToolContent{{Type: "diff", Path: "/w/a.go", OldText: &old, NewText: "b"}},
			},
		},
		{
			name: "tool call update",
			raw:  `{"sessionUpdate":"tool_call_update","toolCallId":"t1","status":"completed"}`,
			want: ToolCallUpdate{ID: "t1", Status: "completed"},
		},
		{
			name: "usage",
			raw:  `{"sessionUpdate":"usage_update","used":10,"size":100,"cost":{"amount":0.5,"currency":"USD"}}`,
			want: Usage{Used: 10, Size: 100, Cost: &Cost{Amount: 0.5, Currency: "USD"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u, _, err := decodeUpdate(json.RawMessage(tt.raw))
			require.NoError(t, err)
			assert.Equal(t, tt.want, u)
		})
	}
}

func TestConn_sessionUpdate(t *testing.T) {
	const marker = "SECRET-REASONING-7f3a"
	var logs bytes.Buffer
	h := newRecorder()
	p := newPeer(t, h, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))

	p.send(t, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":`+
		`{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"`+marker+`"}}}}`)
	p.send(t, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":`+
		`{"sessionUpdate":"hologram","text":"`+marker+`"}}}`)
	p.send(t, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":`+
		`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"done"}}}}`)

	assert.Equal(t, MessageChunk{Content: ContentBlock{Type: "text", Text: "done"}}, h.wait(t))
	h.mu.Lock()
	assert.Len(t, h.updates, 1)
	h.mu.Unlock()
	assert.NotContains(t, logs.String(), marker)
	assert.Contains(t, logs.String(), "variant=agent_thought_chunk")
	assert.Contains(t, logs.String(), "variant=hologram")
}
