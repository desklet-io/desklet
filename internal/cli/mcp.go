package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/jessevdk/go-flags"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/desklet-io/desklet/internal/credentials"
	"github.com/desklet-io/desklet/internal/mcpproxy"
)

const mcpPath = "/mcp"

const (
	mcpHelp = "Serve the Desklet tools to an MCP client over stdin and stdout, using the login from `desklet login`.\n\n" +
		"stdout carries only MCP messages, so --json does not apply; errors and --debug logs go to stderr."
	mcpClients = `Claude Code:
  claude mcp add desklet -- desklet mcp

Codex (~/.codex/config.toml):
  [mcp_servers.desklet]
  command = "desklet"
  args = ["mcp"]

Cursor (~/.cursor/mcp.json):
  {"mcpServers": {"desklet": {"command": "desklet", "args": ["mcp"]}}}

An app opened from the Dock or Finder on macOS does not see your shell's PATH:
put the absolute path from ` + "`command -v desklet`" + ` in "command", such as
/opt/homebrew/bin/desklet.
`
)

type MCPCommand struct {
	CommonHandler
}

func (cmd *MCPCommand) Execute([]string) error {
	if cmd.terminal(cmd.Stdin) {
		_, _ = fmt.Fprintln(cmd.Stderr, "desklet mcp serves MCP on stdin and stdout for an MCP client; Ctrl+C stops it")
	}

	err := cmd.serve()
	if err == nil || errors.Is(err, context.Canceled) {
		return nil
	}
	if _, ok := errors.AsType[*flags.Error](err); ok {
		return err
	}

	msg, hint := err.Error(), ""
	if errors.Is(err, credentials.ErrNotLoggedIn) || errors.Is(err, credentials.ErrLoginRequired) {
		msg = "not logged in: run `desklet login`"
	}
	if re, ok := errors.AsType[*reachError](err); ok {
		msg, hint = re.message(), networkHint(err)
	}
	_, _ = fmt.Fprintf(cmd.Stderr, "desklet mcp: %s\n", clean(msg))
	if hint != "" {
		_, _ = fmt.Fprintf(cmd.Stderr, "hint: %s\n", hint)
	}
	return errSilentExit
}

func (cmd *MCPCommand) serve() error {
	srv, err := cmd.server(true)
	if err != nil {
		return err
	}
	st, err := cmd.store()
	if err != nil {
		return err
	}

	tokens := credentials.NewTokenSource(credentials.TokenSourceOpts{Server: srv, Store: st, Refresher: cmd.oauthClient(srv)})
	proxy := mcpproxy.New(mcpproxy.Opts{
		Endpoint:   srv + mcpPath,
		HTTPClient: cmd.HTTPClient(),
		Auth:       mcpproxy.NewAuth(tokens),
		Version:    cmd.Version,
		Logger:     cmd.logger(),
	})
	return proxy.Run(cmd.Ctx, &mcp.StdioTransport{})
}
