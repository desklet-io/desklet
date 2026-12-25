package cli

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/mcpproxy/mcptest"
)

func runMCP(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = Run(t.Context(), append([]string{"mcp"}, args...), strings.NewReader(""), &out, &errOut, "test")
	return code, out.String(), errOut.String()
}

func TestMCPCommand_Execute_endpoint(t *testing.T) {
	t.Parallel()
	r := mcptest.NewRemote(t)
	dir := t.TempDir()
	r.Credentials(dir)
	r.Down()

	code, stdout, stderr := runMCP(t, "--config-dir", dir)
	assert.Equal(t, 1, code)
	assert.Empty(t, stdout)
	assert.Equal(t, "desklet mcp: cannot reach "+r.URL()+": connection refused\n"+
		"hint: check the network and the proxy (HTTPS_PROXY); an agent's sandbox must allow desklet to connect\n", stderr)
}

func TestMCPCommand_Execute_signIn(t *testing.T) {
	t.Parallel()
	const notSignedIn = "desklet mcp: not logged in: run `desklet login`\n"

	t.Run("no credentials", func(t *testing.T) {
		r := mcptest.NewRemote(t)

		code, stdout, stderr := runMCP(t, "--config-dir", t.TempDir(), "--server", r.URL())
		assert.Equal(t, 1, code)
		assert.Empty(t, stdout)
		assert.Equal(t, notSignedIn, stderr)
		assert.Zero(t, r.MCPRequests())
	})

	t.Run("stdin is a terminal", func(t *testing.T) {
		r := mcptest.NewRemote(t)
		c := Common{Ctx: t.Context(), Stdin: strings.NewReader(""), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{},
			Version: "test", ConfigDir: t.TempDir(), Server: r.URL()}
		c.seams.terminal = func() bool { return true }

		require.ErrorIs(t, runCmd(c, &MCPCommand{}), errSilentExit)
		assert.Empty(t, stdout(c))
		assert.Equal(t, "desklet mcp serves MCP on stdin and stdout for an MCP client; Ctrl+C stops it\n"+notSignedIn, stderr(c))
	})

	t.Run("the refresh token is revoked", func(t *testing.T) {
		r := mcptest.NewRemote(t)
		dir := t.TempDir()
		r.Credentials(dir)
		r.ExpireAccess()
		r.RevokeRefresh()

		code, stdout, stderr := runMCP(t, "--config-dir", dir)
		assert.Equal(t, 1, code)
		assert.Empty(t, stdout)
		assert.Equal(t, notSignedIn, stderr)
	})

	t.Run("logged in to another server", func(t *testing.T) {
		r := mcptest.NewRemote(t)
		dir := t.TempDir()
		r.Credentials(dir)

		code, stdout, stderr := runMCP(t, "--config-dir", dir, "--server", "https://other.example")
		assert.Equal(t, 1, code)
		assert.Empty(t, stdout)
		assert.Equal(t, "desklet mcp: logged in to "+r.URL()+", not https://other.example\n", stderr)
		assert.Zero(t, r.MCPRequests())
	})
}

func TestMCPCommand_Execute_serverText(t *testing.T) {
	t.Parallel()
	r := mcptest.NewRemote(t)
	dir := t.TempDir()
	r.Credentials(dir)
	for range 3 {
		r.FailNextWith(http.StatusBadRequest, "application/json",
			`{"jsonrpc":"2.0","id":1,"error":{"code":-32600,"message":"bad\u001b]0;title\u0007 \u202erequest"}}`)
	}

	code, stdout, stderr := runMCP(t, "--config-dir", dir)
	assert.Equal(t, 1, code)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "desklet mcp: ")
	assert.NotContains(t, stderr, "\x1b")
	assert.NotContains(t, stderr, "\x07")
	assert.NotContains(t, stderr, "\u202e")
}

func TestMCPCommand_Execute_badServer(t *testing.T) {
	t.Parallel()
	code, stdout, stderr := runMCP(t, "--config-dir", t.TempDir(), "--server", "ftp://desklet.test")
	assert.Equal(t, 2, code)
	assert.Empty(t, stdout)
	assert.JSONEq(t, `{"schemaVersion":1,"error":`+
		`{"message":"invalid server \"ftp://desklet.test\": the scheme must be http or https",`+
		`"hint":"see `+"`desklet mcp --help`"+`"}}`, stderr)
}

func TestRun_mcpHelp(t *testing.T) {
	t.Parallel()
	var stdout bytes.Buffer
	code := Run(t.Context(), []string{"mcp", "--help"}, strings.NewReader(""), &stdout, &bytes.Buffer{}, "test")
	require.Equal(t, 0, code)
	for _, want := range []string{
		"--json does not apply", "claude mcp add desklet -- desklet mcp", "[mcp_servers.desklet]", `"mcpServers"`,
		"`command -v desklet`", "using the login\nfrom `desklet login`", "\nClaude Code:\n  claude mcp add desklet -- desklet mcp\n",
	} {
		assert.Contains(t, stdout.String(), want)
	}
}
