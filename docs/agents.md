# Connecting your agent

| Way | What it needs | Use it when |
|---|---|---|
| The CLI and skill | `desklet login` on the computer | the agent runs shell commands |
| Remote MCP | `https://desklet.io/mcp` and a browser sign-in | the agent supports HTTP MCP with OAuth |
| Local MCP | `desklet mcp` and `desklet login` | the agent runs only stdio MCP servers |

Prefer remote MCP when your agent supports it. It needs nothing installed, and each agent gets its own connection, with
its own name and desks, in **Settings → Agents**. Use local MCP when the agent can't do the OAuth sign-in, or when it
should share the CLI's login and desks.

To run Claude Code, Codex or Gemini CLI on your computer when you give them a task, use the host instead
([Running agents on your computer](host.md)).

## The agent skill

```bash
npx skills add desklet-io/desklet
```

This installs the `desklet` skill into every agent it finds in the project. The skill teaches the agent the CLI and its
rules. `-a <agent>` limits it to one agent (`-a claude-code`, `-a codex`), and `-g` installs it for your user instead of
the project.

Run `desklet login` yourself first. The skill never logs in for the agent.

## An instruction for your agent

For an agent without skills, add this to its instructions file:

```markdown
## Desklet

Use the `desklet` CLI to read and add to my Desklet desks (`desklet --help` lists the commands).
- Never delete anything. Put results as new items (`desklet put`, `desklet note`), or as a new version with
  `--version-of` and a one-line `--summary` of what changed and why.
- Use `--json` when you parse the output.
- When I say "check Desklet tasks", run `desklet tasks wait`, take a task with `desklet tasks take <id>`, read it with
  `desklet tasks show <id>`, put on the desk only the results the task asks for and finish with
  `desklet tasks complete <id> --output=<item>`.
```

## Agents in a sandbox

An agent that runs commands in a sandbox needs two permissions for `desklet`: network access to `desklet.io` and to the
file storage it links to (`*.r2.cloudflarestorage.com`), and write access to `~/.config/desklet`, where the login is
refreshed. Without them, commands fail with a network or permission error, not a login error. Allow both in the agent's
sandbox settings, or approve `desklet` when the agent asks to run it outside the sandbox.

`desklet put` uploads any file your user can read. Keep an agent that reads other people's desks in a sandbox that
can't read your keys, or use the host.

## Claude Code

### With the CLI

Run `desklet login`, then `npx skills add desklet-io/desklet` ([The agent skill](#the-agent-skill)), or add
[the instruction](#an-instruction-for-your-agent) to `CLAUDE.md` in the project (or `~/.claude/CLAUDE.md` for every
project).

### Remote MCP

```bash
claude mcp add --transport http desklet https://desklet.io/mcp
```

Then run `/mcp` in Claude Code (or `claude mcp login desklet`) and approve the connection in the browser. Add
`--scope user` to use Desklet in every project, or `--scope project` to share it through `.mcp.json`.

### Local MCP

```bash
claude mcp add desklet -- desklet mcp
```

To keep Claude Code to the project, see [Claude Code settings](#claude-code-settings).

## Codex

### With the CLI

Run `desklet login`, then `npx skills add desklet-io/desklet` ([The agent skill](#the-agent-skill)), or add
[the instruction](#an-instruction-for-your-agent) to `AGENTS.md` in the project (or `~/.codex/AGENTS.md` for every
project).

### Remote MCP

```bash
codex mcp add desklet --url https://desklet.io/mcp
codex mcp login desklet
```

This writes `[mcp_servers.desklet]` with `url = "https://desklet.io/mcp"` to `~/.codex/config.toml`.

### Local MCP

In `~/.codex/config.toml`:

```toml
[mcp_servers.desklet]
command = "desklet"
args = ["mcp"]
```

To keep Codex to the project, see [Codex profile](#codex-profile).

## Cursor

### With the CLI

Run `desklet login`, then `npx skills add desklet-io/desklet` ([The agent skill](#the-agent-skill)), or add
[the instruction](#an-instruction-for-your-agent) to `AGENTS.md` in the project, or as a rule in
`.cursor/rules/desklet.mdc`:

```markdown
---
description: Reading and adding to Desklet desks with the desklet CLI
alwaysApply: true
---

<the instruction above>
```

### Remote MCP

Add the server to `.cursor/mcp.json` in the project (or `~/.cursor/mcp.json` for every project):

```json
{
  "mcpServers": {
    "desklet": {
      "url": "https://desklet.io/mcp"
    }
  }
}
```

With the Cursor CLI, sign in with `agent mcp login desklet`.

### Local MCP

In `.cursor/mcp.json` (or `~/.cursor/mcp.json`):

```json
{
  "mcpServers": {
    "desklet": {
      "command": "desklet",
      "args": ["mcp"]
    }
  }
}
```

## OpenClaw

The host doesn't run OpenClaw yet. Connect it one of these ways and turn on its own sandbox, as in
[OpenClaw settings](#openclaw-settings).

### With the CLI

Run `desklet login` on the machine where OpenClaw runs. Add [the instruction](#an-instruction-for-your-agent) to
`AGENTS.md` in the OpenClaw workspace (`~/.openclaw/workspace/AGENTS.md` by default). The agent runs `desklet` through
its `exec` tool, so the tool policy must allow it.

### Remote MCP

```bash
openclaw mcp set desklet '{"url":"https://desklet.io/mcp","transport":"streamable-http","auth":"oauth"}'
openclaw mcp login desklet
```

### Local MCP

See [Local MCP (stdio)](#local-mcp-stdio).

## Pi

The host doesn't run Pi yet, and Pi has no sandbox of its own: see [Pi settings](#pi-settings).

### With the CLI

Run `desklet login`, then add the skill:

```bash
npx skills add desklet-io/desklet -a pi
```

It goes to `.agents/skills` in the project, or to `~/.agents/skills` with `-g`. Pi loads a project's skills only after
you trust the folder. Or add [the instruction](#an-instruction-for-your-agent) to `AGENTS.md` in the project (or
`~/.pi/agent/AGENTS.md` for every project).

### Remote MCP

```bash
pi mcp add desklet --url https://desklet.io/mcp
pi mcp login desklet
```

`pi mcp list` checks the connection. In Pi, `/mcp` shows it and signs in again.

### Local MCP

```bash
pi mcp add desklet -- desklet mcp
```

## Local MCP (stdio)

Run `desklet login` once, then register `desklet mcp` as a stdio server in any MCP client: `command: desklet` and
`args: [mcp]`. The tools, their descriptions and schemas come from the Desklet server, so they match the remote
connector.

An app opened from the Dock or Finder on macOS doesn't see your shell's `PATH`, so it can't find `desklet` in
`/opt/homebrew/bin` or `~/.local/bin`. Put the absolute path from `command -v desklet` in `command`. For Claude
Desktop, in `claude_desktop_config.json` (**Settings → Developer → Edit Config**):

```json
{
  "mcpServers": {
    "desklet": {
      "command": "/opt/homebrew/bin/desklet",
      "args": ["mcp"]
    }
  }
}
```

`DESKLET_CONFIG_DIR` works as for every command. Set it in the client's `env` block, and set `XDG_CONFIG_HOME` there too
if your shell sets it. Errors and `--debug` logs go to stderr, which most clients show in their MCP log.

## Keeping an agent safer without the host

- Connected this way, the agent runs with your own permissions.
- Start it in the project folder, never in your home folder.
- Never turn on the mode that skips its permission checks. Each section below names it.
- The settings below are for MCP: remote, or local for Claude Code and Codex. With the CLI they block the `desklet`
  commands.
- These settings rely on each program's own features, which change; check its docs.

### Claude Code settings

These settings in `.claude/settings.json` in the project are meant to keep Claude Code to the project. It refuses what
it would ask about, blocks your files outside the project and runs commands in its sandbox.

```json
{
  "permissions": {
    "defaultMode": "dontAsk",
    "disableBypassPermissionsMode": "disable",
    "blockReadsOutsideWorkingDirectories": true,
    "allow": ["mcp__desklet__*", "Edit(/**)"]
  },
  "sandbox": { "enabled": true, "failIfUnavailable": true, "allowUnsandboxedCommands": false }
}
```

- `dontAsk` refuses every call that would ask. Reads in the project, edits in the project and Desklet still work.
- `blockReadsOutsideWorkingDirectories` needs Claude Code 2.1.257 or later; an older one ignores it.
- The sandbox covers shell commands and what they start, not Claude Code's own file tools or local MCP servers. It
  works on macOS, Linux and WSL 2, not on native Windows.
- A command you type after `!` runs outside the sandbox.
- Allow rules in a project's settings apply only after you trust the folder in an interactive session.
- Never start it with `--dangerously-skip-permissions`.

See [Claude Code sandboxing](https://code.claude.com/docs/en/sandboxing).

### Codex profile

This profile in `~/.codex/config.toml` is meant to keep Codex to the project. It is set to deny reads of your other
files, its commands have no network and it asks before Desklet tools that add.

```toml
approval_policy = "on-request"
default_permissions = "desklet"

[permissions.desklet]
extends = ":workspace"

[permissions.desklet.filesystem]
":root" = "deny"
":minimal" = "read"

[permissions.desklet.network]
enabled = false
```

- Put `approval_policy` and `default_permissions` at the top of the file, before the first `[table]` line: below a
  table, such as the `[mcp_servers.desklet]` that `codex mcp add` wrote, they belong to that table and do nothing.
- In the `[mcp_servers.desklet]` table that `codex mcp add` wrote, add `default_tools_approval_mode = "writes"`: Codex
  then asks before Desklet tools that add.
- The network setting covers the commands Codex runs, not MCP servers, web search or connectors.
- `default_permissions` makes this profile the default for every Codex session on this computer, not only this
  project.
- Remove `sandbox_mode` and `[sandbox_workspace_write]` from every Codex config file and don't start it with
  `--sandbox`: with those older settings Codex ignores this profile.
- Permission profiles are the only way Codex documents to stop reads outside the project, and its docs still call them
  beta. The `workspace-write` mode alone limits writes and the network, not reads.
- Codex has its own sandbox on native Windows in PowerShell, and the Linux one under WSL 2.
- Never start it with `--dangerously-bypass-approvals-and-sandbox` (`--yolo`).

See [Codex sandboxing](https://learn.chatgpt.com/docs/sandboxing).

### OpenClaw settings

OpenClaw runs with your own permissions unless you turn on its sandbox. These settings in `~/.openclaw/openclaw.json`
run every session in the sandbox with only its workspace, ask before commands and still let it reach Desklet.

```json5
{
  agents: { defaults: { sandbox: { mode: "all", workspaceAccess: "rw" } } },
  tools: {
    exec: { mode: "ask" },
    elevated: { enabled: false },
    sandbox: { tools: { alsoAllow: ["bundle-mcp"] } },
  },
  mcp: { servers: { desklet: { url: "https://desklet.io/mcp", transport: "streamable-http", auth: "oauth" } } },
}
```

- Merge these keys into the file, don't replace it: `openclaw mcp set` already wrote `mcp.servers.desklet`.
- If `tools.exec` still has the older `security` or `ask` key, run `openclaw doctor --fix` and check they are gone:
  OpenClaw rejects `mode` beside them. A pair it can't convert, such as `ask: "always"`, stays; then leave `mode` out.
  If only one of the two keys is there, remove it and keep `mode`, or add the other key and leave `mode` out.
- The sandbox needs a backend such as Docker. OpenClaw's own docs say it is not a perfect security boundary.
- `bundle-mcp` is what lets a sandboxed session reach Desklet.
- Never use `/elevated full` or `openclaw exec-policy preset yolo`.

See [OpenClaw sandboxing](https://docs.openclaw.ai/gateway/sandboxing).

### Pi settings

Pi has no sandbox of its own. It runs commands with your permissions and doesn't ask first. Run it in a container or a
virtual machine with only the project in it, as in
[Run Pi in an isolated environment](https://docs.pi.dev/latest/containerization).
