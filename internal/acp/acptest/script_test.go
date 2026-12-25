package acptest

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
	"github.com/desklet-io/desklet/internal/proc"
)

func TestServe_prompt(t *testing.T) {
	tests := []struct {
		name     string
		text     string
		said     string
		variants []string
		stop     string
	}{
		{
			name:     "say in three-character chunks",
			text:     "#fake say hello",
			said:     "hello",
			variants: []string{"agent_message_chunk", "agent_message_chunk"},
		},
		{
			name:     "think is a thought chunk",
			text:     "#fake think secret-marker\n#fake say ok",
			said:     "ok",
			variants: []string{"agent_thought_chunk", "agent_message_chunk"},
		},
		{
			name:     "no script says the first line",
			text:     "fix the bug\nplease",
			said:     "fix the bug",
			variants: []string{"agent_message_chunk", "agent_message_chunk", "agent_message_chunk", "agent_message_chunk"},
		},
		{
			name:     "tool, plan and usage",
			text:     "#fake tool Read\n#fake plan a|b|c\n#fake usage 10 100",
			variants: []string{"tool_call", "tool_call_update", "plan", "usage_update"},
		},
		{
			name:     "run is a completed execute call",
			text:     "#fake run go test",
			variants: []string{"tool_call", "tool_call_update"},
		},
		{
			name:     "stop ends the script with its reason",
			text:     "#fake say ok\n#fake stop max_tokens\n#fake say never",
			said:     "ok",
			variants: []string{"agent_message_chunk"},
			stop:     "max_tokens",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := serve(t, Opts{})
			c.prompt(t, c.newSession(t, t.TempDir(), "[]"), tt.text)

			te := c.collect(t, nil)
			assert.Equal(t, tt.said, te.said)
			assert.Equal(t, tt.variants, te.variants)
			assert.Equal(t, cmp.Or(tt.stop, "end_turn"), te.end["result"].(map[string]any)["stopReason"])
		})
	}
}

func TestServe_edit(t *testing.T) {
	dir := t.TempDir()
	c := serve(t, Opts{})
	session := c.newSession(t, dir, "[]")
	c.prompt(t, session, "#fake edit notes.txt new text")

	te := c.collect(t, nil)
	assert.Equal(t, []string{"tool_call", "tool_call_update"}, te.variants)

	data, err := os.ReadFile(filepath.Join(dir, "notes.txt"))
	require.NoError(t, err)
	assert.Equal(t, "new text", string(data))

	c.prompt(t, session, "#fake delete notes.txt")
	te = c.collect(t, nil)
	require.Nil(t, te.end["error"])
	assert.Equal(t, []string{"tool_call", "tool_call_update"}, te.variants)
	assert.NoFileExists(t, filepath.Join(dir, "notes.txt"))
}

func TestServe_link(t *testing.T) {
	dir := t.TempDir()
	c := serve(t, Opts{})
	c.prompt(t, c.newSession(t, dir, "[]"), "#fake link target.txt link.txt")
	assert.Equal(t, "linked link.txt", c.collect(t, nil).said)

	target, err := os.Readlink(filepath.Join(dir, "link.txt"))
	require.NoError(t, err)
	assert.Equal(t, "target.txt", target)
}

func TestServe_then(t *testing.T) {
	dir := t.TempDir()
	c := serve(t, Opts{})
	session := c.newSession(t, dir, "[]")

	c.prompt(t, session, "#fake then say first\n#fake then say second\n#fake say queued")
	assert.Equal(t, "queued", c.collect(t, nil).said)

	for _, want := range []string{"first", "second", "plain prompt"} {
		c.prompt(t, session, "plain prompt")
		assert.Equal(t, want, c.collect(t, nil).said)
	}

	c.prompt(t, session, "#fake then say from a later process")
	c.collect(t, nil)

	later := serve(t, Opts{})
	later.prompt(t, later.newSession(t, dir, "[]"), "the ask")
	assert.Equal(t, "from a later process", later.collect(t, nil).said)
}

func TestServe_git(t *testing.T) {
	dir := gittest.Repo(t, true)
	c := serve(t, Opts{})
	c.prompt(t, c.newSession(t, dir, "[]"), strings.Join([]string{
		"#fake edit a.txt one",
		"#fake commit add a",
		"#fake edit README.md changed",
		"#fake commit change readme",
		"#fake restore README.md",
		"#fake rename a.txt b/a.txt",
	}, "\n"))

	te := c.collect(t, nil)
	require.Nil(t, te.end["error"])
	assert.Contains(t, te.said, "committed "+gittest.Run(t, dir, "rev-parse", "HEAD"))
	assert.Equal(t, "3", gittest.Run(t, dir, "rev-list", "--count", "HEAD"))

	readme, err := os.ReadFile(filepath.Join(dir, "README.md"))
	require.NoError(t, err)
	assert.Equal(t, "hello\n", string(readme), "restore puts back the version before the last commit")

	moved, err := os.ReadFile(filepath.Join(dir, "b", "a.txt"))
	require.NoError(t, err)
	assert.Equal(t, "one", string(moved))
	assert.NoFileExists(t, filepath.Join(dir, "a.txt"))
}

func TestServe_record(t *testing.T) {
	record := t.TempDir()
	t.Setenv("FAKE_ACP_RECORD", record)

	c := serve(t, Opts{})
	session := c.newSession(t, t.TempDir(), "[]")
	c.send(t, `{"jsonrpc":"2.0","id":3,"method":"session/set_mode","params":{"sessionId":"`+session+`","modeId":"plan"}}`)
	require.Nil(t, c.next(t)["error"])
	c.send(t, `{"jsonrpc":"2.0","id":4,"method":"session/set_mode","params":{"sessionId":"`+session+`","modeId":"yolo"}}`)
	assert.NotNil(t, c.next(t)["error"])

	c.prompt(t, session, "the work")
	c.collect(t, nil)

	c.send(t, `{"jsonrpc":"2.0","id":5,"method":"session/resume","params":{"sessionId":"old","cwd":"/","mcpServers":[]}}`)
	resumed := c.next(t)["result"].(map[string]any)
	assert.Equal(t, "default", resumed["modes"].(map[string]any)["currentModeId"])
	c.prompt(t, "old", "the question")
	c.collect(t, nil)

	for name, want := range map[string]string{
		"1.txt": "call: new\nmode: plan\nset: \n\nthe work",
		"2.txt": "call: resume\nmode: default\nset: \n\nthe question",
	} {
		data, err := os.ReadFile(filepath.Join(record, name))
		require.NoError(t, err)
		assert.Equal(t, want, string(data))
	}
}

func TestServe_ask(t *testing.T) {
	tests := []struct {
		name    string
		text    string
		outcome string
		said    string
	}{
		{name: "allowed", text: "#fake ask Run tests", outcome: `{"outcome":"selected","optionId":"allow"}`, said: "allowed"},
		{name: "rejected", text: "#fake ask Run tests", outcome: `{"outcome":"selected","optionId":"reject"}`, said: "rejected"},
		{name: "cancelled", text: "#fake ask Run tests", outcome: `{"outcome":"cancelled"}`, said: "cancelled"},
		{name: "withdrawn", text: "#fake ask Run tests\n#fake withdraw", said: "cancelled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := serve(t, Opts{})
			c.prompt(t, c.newSession(t, t.TempDir(), "[]"), tt.text)

			var askID any
			te := c.collect(t, func(msg map[string]any) {
				switch msg["method"] {
				case "session/request_permission":
					askID = msg["id"]
					options := msg["params"].(map[string]any)["options"].([]any)
					assert.Len(t, options, 2)
					if tt.outcome != "" {
						c.send(t, `{"jsonrpc":"2.0","id":`+jsonID(askID)+`,"result":{"outcome":`+tt.outcome+`}}`)
					}
				case "$/cancel_request":
					assert.Equal(t, askID, msg["params"].(map[string]any)["requestId"])
					c.send(t, `{"jsonrpc":"2.0","id":`+jsonID(askID)+`,"result":{"outcome":{"outcome":"cancelled"}}}`)
				default:
					t.Fatalf("unexpected message %v", msg)
				}
			})
			assert.Equal(t, tt.said, te.said)
		})
	}
}

func jsonID(id any) string {
	return strconv.FormatFloat(id.(float64), 'f', -1, 64)
}

func TestServe_endings(t *testing.T) {
	t.Run("wait ends cancelled after session/cancel", func(t *testing.T) {
		c := serve(t, Opts{})
		session := c.newSession(t, t.TempDir(), "[]")
		c.prompt(t, session, "#fake say working\n#fake wait\n#fake say never")

		go func() {
			time.Sleep(10 * time.Millisecond)
			c.send(t, `{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"`+session+`"}}`)
		}()
		te := c.collect(t, nil)
		assert.Equal(t, "working", te.said)
		assert.Equal(t, "cancelled", te.end["result"].(map[string]any)["stopReason"])
	})

	t.Run("fail answers a JSON-RPC error", func(t *testing.T) {
		c := serve(t, Opts{})
		c.prompt(t, c.newSession(t, t.TempDir(), "[]"), "#fake fail model overloaded")

		te := c.collect(t, nil)
		assert.Equal(t, map[string]any{"code": float64(codeInternalError), "message": "Internal error",
			"data": map[string]any{"message": "model overloaded"}}, te.end["error"])
	})

	t.Run("an unknown verb answers an error", func(t *testing.T) {
		c := serve(t, Opts{})
		c.prompt(t, c.newSession(t, t.TempDir(), "[]"), "#fake dance")

		te := c.collect(t, nil)
		assert.Equal(t, `unknown fake action "dance"`, te.end["error"].(map[string]any)["message"])
	})
}

func TestServe_mcp(t *testing.T) {
	var gotRun string
	server := mcp.NewServer(&mcp.Implementation{Name: "desk"}, nil)
	server.AddTool(&mcp.Tool{Name: "put_item", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "put " + string(req.Params.Arguments)}}}, nil
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			gotRun = r.Header.Get("X-Desklet-Run")
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	c := serve(t, Opts{})
	servers := `[{"type":"http","name":"desklet","url":"` + ts.URL + `","headers":[{"name":"X-Desklet-Run","value":"run_1"}]}]`
	c.prompt(t, c.newSession(t, t.TempDir(), servers), `#fake mcp put_item {"title":"Result"}`)

	te := c.collect(t, nil)
	assert.Equal(t, `put {"title":"Result"}`, te.said)
	assert.Equal(t, "run_1", gotRun)
}

func TestServe_child(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	cmd := exec.Command(Build(t))
	cmd.Dir = dir
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	c := newClient(t, stdout, stdin)
	c.prompt(t, c.newSession(t, dir, "[]"), "#fake child")
	te := c.collect(t, nil)
	require.Nil(t, te.end["error"])

	entries, err := os.ReadDir(filepath.Join(dir, ".fakeacp"))
	require.NoError(t, err)
	pids := make([]string, 0, len(entries))
	for _, e := range entries {
		pids = append(pids, e.Name())
	}
	require.Len(t, pids, 2)
	assert.Contains(t, pids, strconv.Itoa(cmd.Process.Pid))

	for _, name := range pids {
		if name == strconv.Itoa(cmd.Process.Pid) {
			continue
		}
		pid, err := strconv.Atoi(name)
		require.NoError(t, err)
		_, err = proc.Identity(pid)
		require.NoError(t, err, "the child is alive")
		child, err := os.FindProcess(pid)
		require.NoError(t, err)
		assert.NoError(t, child.Kill())
	}
}
