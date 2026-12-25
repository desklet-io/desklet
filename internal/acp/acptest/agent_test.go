package acptest

import (
	"bufio"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type client struct {
	w     io.Writer
	lines chan string
}

func newClient(t *testing.T, r io.Reader, w io.Writer) *client {
	t.Helper()

	c := &client{w: w, lines: make(chan string, 1000)}
	go func() {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64<<10), maxLine)
		for sc.Scan() {
			c.lines <- sc.Text()
		}
		close(c.lines)
	}()
	return c
}

func serve(t *testing.T, opts Opts) *client {
	t.Helper()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() {
		_ = Serve(inR, outW, opts)
		_ = outW.Close()
	}()
	t.Cleanup(func() { _ = inW.Close() })
	return newClient(t, outR, inW)
}

func (c *client) send(t *testing.T, line string) {
	t.Helper()
	_, err := io.WriteString(c.w, line+"\n")
	require.NoError(t, err)
}

func (c *client) next(t *testing.T) map[string]any {
	t.Helper()
	select {
	case line, ok := <-c.lines:
		require.True(t, ok, "the agent closed its stdout")
		var msg map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &msg), line)
		return msg
	case <-time.After(time.Minute):
		t.Fatal("no line from the agent")
		return nil
	}
}

func (c *client) newSession(t *testing.T, cwd, servers string) string {
	t.Helper()
	c.send(t, `{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":`+quote(cwd)+`,"mcpServers":`+servers+`}}`)
	msg := c.next(t)
	require.Nil(t, msg["error"])
	return msg["result"].(map[string]any)["sessionId"].(string)
}

func (c *client) prompt(t *testing.T, session, text string) {
	t.Helper()
	c.send(t, `{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"`+session+
		`","prompt":[{"type":"text","text":`+quote(text)+`}]}}`)
}

type turnEnd struct {
	said     string
	variants []string
	end      map[string]any
}

func (c *client) collect(t *testing.T, onRequest func(msg map[string]any)) turnEnd {
	t.Helper()

	var te turnEnd
	for {
		msg := c.next(t)
		switch {
		case msg["id"] == float64(2) && msg["method"] == nil:
			te.end = msg
			return te
		case msg["method"] == "session/update":
			update := msg["params"].(map[string]any)["update"].(map[string]any)
			variant := update["sessionUpdate"].(string)
			te.variants = append(te.variants, variant)
			if variant == "agent_message_chunk" {
				te.said += update["content"].(map[string]any)["text"].(string)
			}
		case onRequest != nil:
			onRequest(msg)
		default:
			t.Fatalf("unexpected message %v", msg)
		}
	}
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestServe_initialize(t *testing.T) {
	tests := []struct {
		name string
		opts Opts
		want string
	}{
		{
			name: "defaults",
			want: `{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"promptCapabilities":{},
				"mcpCapabilities":{"http":true,"sse":false},"sessionCapabilities":{"close":{},"resume":{}}},
				"authMethods":[],"agentInfo":{"name":"fake-acp","version":"1.0.0"}}`,
		},
		{
			name: "every option off",
			opts: Opts{Protocol: 2, NoLoad: true, NoResume: true, NoHTTP: true, AuthRequired: true},
			want: `{"protocolVersion":2,"agentCapabilities":{"loadSession":false,"promptCapabilities":{},
				"mcpCapabilities":{"http":false,"sse":false},"sessionCapabilities":{"close":{}}},
				"authMethods":[{"id":"login","name":"Log in"}],"agentInfo":{"name":"fake-acp","version":"1.0.0"}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := serve(t, tt.opts)
			c.send(t, `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{}}}`)

			got, err := json.Marshal(c.next(t)["result"])
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(got))
		})
	}

	t.Run("auth required refuses a session", func(t *testing.T) {
		c := serve(t, Opts{AuthRequired: true})
		c.send(t, `{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"/","mcpServers":[]}}`)
		assert.Equal(t, float64(codeAuthRequired), c.next(t)["error"].(map[string]any)["code"])
	})

	t.Run("no load answers method not found", func(t *testing.T) {
		c := serve(t, Opts{NoLoad: true})
		c.send(t, `{"jsonrpc":"2.0","id":1,"method":"session/load","params":{"sessionId":"s","cwd":"/","mcpServers":[]}}`)
		assert.Equal(t, float64(codeMethodNotFound), c.next(t)["error"].(map[string]any)["code"])
	})
}
