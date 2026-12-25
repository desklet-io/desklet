package main

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/mcpproxy/mcptest"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type mcpProcess struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdout  *syncBuffer
	stderr  *syncBuffer
	session *mcp.ClientSession
}

func buildBinary(t *testing.T, tags ...string) string {
	t.Helper()
	return goBuild(t, "desklet", ".", "-tags", strings.Join(append(tags, "forceposix"), ","))
}

func goBuild(t *testing.T, name, pkg string, flags ...string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), name)
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	args := append(append([]string{"build", "-o", bin}, flags...), pkg)
	out, err := exec.Command("go", args...).CombinedOutput()
	require.NoError(t, err, string(out))
	return bin
}

func startMCP(t *testing.T, bin string, r *mcptest.Remote, configDir string) *mcpProcess {
	t.Helper()
	cmd := exec.Command(bin, "mcp")
	cmd.Env = append(os.Environ(), "DESKLET_CONFIG_DIR="+configDir, "DESKLET_SERVER="+r.URL())
	p := &mcpProcess{cmd: cmd, stdout: &syncBuffer{}, stderr: &syncBuffer{}}
	cmd.Stderr = p.stderr

	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	p.stdin = stdin

	transport := &mcp.IOTransport{
		Reader: struct {
			io.Reader
			io.Closer
		}{io.TeeReader(stdout, p.stdout), stdout},
		Writer: stdin,
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "test"}, nil)
	p.session, err = client.Connect(t.Context(), transport, nil)
	require.NoError(t, err, p.stderr.String())
	return p
}

func (p *mcpProcess) exercise(t *testing.T) {
	t.Helper()
	var names []string
	for tool, err := range p.session.Tools(t.Context(), nil) {
		require.NoError(t, err)
		names = append(names, tool.Name)
	}
	assert.Contains(t, names, mcptest.ToolEcho)

	res, err := p.session.CallTool(t.Context(), &mcp.CallToolParams{Name: mcptest.ToolEcho, Arguments: map[string]any{"text": "hi"}})
	require.NoError(t, err)
	require.Len(t, res.Content, 1)
	assert.JSONEq(t, `{"text":"hi"}`, res.Content[0].(*mcp.TextContent).Text)
}

func (p *mcpProcess) wait(t *testing.T) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- p.cmd.Wait() }()
	select {
	case err := <-done:
		require.NoError(t, err, p.stderr.String())
	case <-time.After(time.Minute):
		t.Fatalf("desklet mcp did not exit: %s", p.stderr.String())
	}
}

func (p *mcpProcess) assertJSONRPCOnly(t *testing.T) {
	t.Helper()
	sc := bufio.NewScanner(bytes.NewReader([]byte(p.stdout.String())))
	lines := 0
	for sc.Scan() {
		lines++
		_, err := jsonrpc.DecodeMessage(sc.Bytes())
		assert.NoError(t, err, "stdout line %q", sc.Text())
	}
	assert.GreaterOrEqual(t, lines, 3)
}

func TestMCP_subprocess(t *testing.T) {
	t.Parallel()
	bin := buildBinary(t)
	remote := func(t *testing.T) (*mcptest.Remote, string) {
		r := mcptest.NewRemote(t)
		configDir := t.TempDir()
		r.Credentials(configDir)
		return r, configDir
	}

	t.Run("stdin closed", func(t *testing.T) {
		r, configDir := remote(t)
		p := startMCP(t, bin, r, configDir)
		p.exercise(t)

		require.NoError(t, p.stdin.Close())
		p.wait(t)
		assert.Equal(t, 0, p.cmd.ProcessState.ExitCode())
		_ = p.session.Close()

		p.assertJSONRPCOnly(t)
		assert.Empty(t, p.stderr.String())
	})

	t.Run("SIGTERM", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("no SIGTERM on windows")
		}
		r, configDir := remote(t)
		p := startMCP(t, bin, r, configDir)
		p.exercise(t)

		require.NoError(t, p.cmd.Process.Signal(syscall.SIGTERM))
		p.wait(t)
		assert.Equal(t, 0, p.cmd.ProcessState.ExitCode())
		_ = p.session.Close()

		p.assertJSONRPCOnly(t)
		assert.Empty(t, p.stderr.String())
	})
}
