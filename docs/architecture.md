# Architecture

One binary, `desklet`, plays two roles:

- **The CLI client.** People and agents run `desklet login`, `ls`, `get`, `put`, `tasks`, `mcp` and the rest. Each
  command makes a few calls to the Desklet Agent API and prints the result.
- **The host.** `desklet host run` is a long-running daemon on a person's computer. It takes tasks from Desklet,
  runs a coding agent (a runtime) on a local folder, usually inside a sandbox, and posts the run's messages, changes
  and report back.

The Desklet service enforces every rule. The client never decides what a person may do; it sends the request and shows
the answer.

## Packages

| Group | Package | What it does |
|---|---|---|
| CLI client | `cli` | Commands, flags, output (text or JSON), the early sandbox dispatch |
| | `agentapi` | The Agent API client: desks, items, files, tasks, retries |
| | `oauth` | The device login and token refresh |
| | `credentials` | Saved tokens and the token source that refreshes them |
| | `atomicfile` | Atomic file writes, with a short retry while Windows holds a file busy |
| | `share` | Share codes and links for `desklet receive` |
| | `httpx` | HTTP helpers the clients share: error excerpts, Retry-After, no redirects, URLs kept out of errors |
| | `mcpproxy` | The local stdio MCP server that forwards to Desklet |
| Host | `host` | The Supervisor, the runner of one run, ask runs, copies, review and report passes |
| | `hostapi` | The Host API client: sync, commands, run states, messages, changes |
| | `hoststate` | The host directory: config, folders, runs, program homes, logs, atomic writes |
| | `runtimes` | Built-in runtimes, detection, environment, program homes, launch |
| | `acp` | The Agent Client Protocol connection to the runtime's adapter |
| | `folders` | Folder rules, separate copies (git worktrees), the base of a run, apply |
| | `changes` | Snapshots, git diffs, patches and the object store check |
| | `gitops` | Git work on the person's repository: branch checks and lists, creating and deleting branches, the task commit built from verified objects, merges with their conflict sets and resolutions, branch moves by compare-and-swap that bring a checked-out folder along, and pushes that never force and create a remote branch only when none is there |
| | `forge` | Pull requests through the forge's own tool: GitHub through `gh`, its sign-in state, finding an open pull request or opening one |
| | `review` | Review rules and the signals built from a run's changes |
| | `report` | The agent's report: extract it, clean it, merge it with the facts |
| | `service` | The login service: launchd, systemd, schtasks |
| | `proc` | Process groups, resource limits, Stop, Freeze and Thaw |
| | `display` | Text for prompts and output: one line, control characters stripped, paths in `~/…` form |
| Protection | `sandbox` | The policy, bubblewrap on Linux, Seatbelt on macOS, git checks after a run |
| | `netproxy` | The run's network proxy and its network rules |
| | `gateway` | The model and MCP gateway: the program reaches its vendor and Desklet only through it |
| Test doubles | `fakedesklet` | An in-memory Desklet server for command and e2e tests |
| | `acp/acptest` | A fake ACP agent driven by a `#fake` script in the prompt |
| | `mcpproxy/mcptest` | A remote MCP server on top of `fakedesklet` |
| | `folders/gittest` | Throwaway git repositories |
| | `cli/ptytest` | A real terminal for tests that type an answer |

## Imports

Generated with `go list -tags forceposix -f '{{.ImportPath}}: {{join .Imports " "}}' ./internal/...`, internal
packages only:

```
cli         -> agentapi credentials display folders forge gateway gitops host hostapi
               hoststate httpx mcpproxy netproxy oauth review runtimes sandbox service share
host        -> acp changes credentials display folders forge gateway gitops hostapi
               hoststate httpx netproxy oauth proc report review runtimes sandbox
runtimes    -> folders gateway hoststate netproxy proc sandbox
hoststate   -> atomicfile changes credentials hostapi netproxy proc sandbox
review      -> changes report
folders     -> changes
gitops      -> changes
forge       -> changes gitops
sandbox     -> changes display proc
display     -> folders
mcpproxy    -> credentials
credentials -> atomicfile oauth
share       -> agentapi httpx
agentapi    -> httpx
hostapi     -> httpx
oauth       -> httpx

leaves: acp atomicfile changes gateway httpx netproxy proc report service
```

A leaf imports no other internal package. Keep it that way: a new import into a leaf is a design change.

## A run

1. `hostapi`: the host's sync loop (`host` connector) reports the folders and runtimes and receives commands.
2. `host`: a start command reaches `Supervisor.Start`, which checks the folder, the runtime and protection, then
   launches a runner.
3. `folders`: for a folder that uses separate copies, the runner makes a git worktree on a `desklet/…` branch;
   `changes` records the base the review compares against.
4. `runtimes`: the detected runtime gives the environment, the program home and the launch command.
5. `netproxy` and `gateway`: a protected run gets its own proxy and gateway listener; the program sees only their
   addresses, never the model key.
6. `sandbox`: `NewPolicy` builds what the run may read and write, `sandbox.Wrap` puts the command under bubblewrap or
   Seatbelt.
7. `acp`: the runner initializes the adapter, opens a session, sets the mode and model, and sends the prompt.
8. `host`: messages and permission requests go to Desklet as the agent works; answers come back as commands.
9. `changes` and `review`: after each turn the runner reads the end state, checks the object store and builds the
   signals.
10. `report` and `hostapi`: the agent's report is merged with the facts, and the changes, report and final run state
    are posted back.

Inside the sandbox, desklet runs as the init process: `desklet host sandbox-init` bridges the proxy and gateway into the
sandbox (Linux) or supervises the run's processes (macOS), and `desklet host sandbox-probe` checks what the sandbox
allows. `cli.Run` dispatches both before flag parsing. After the run, outside the sandbox, `sandbox.RedirectCheck`
removes git files that could redirect git, and the refs check reports every ref the run changed.

## Build tags

| Tag | Use |
|---|---|
| `forceposix` | Every build and test: POSIX flags on Windows too |
| `fakeacp` | The fake runtime; the e2e tests build the binary with it |
| `release` | The snapshot tests in the repository root (`make release-test`) |

## Tests

- Unit tests run against `httptest` servers and assert the exact request sent.
- Command tests in `internal/cli` run each command against `fakedesklet`.
- The e2e tests in `cmd/desklet` build the binary and run the host with the fake runtime.
- The escape tests in `internal/sandbox` (`escape_*_test.go`) try to leave the sandbox for real.
- Drift tests keep the docs and the code in step:

| Test | Guards |
|---|---|
| `TestSkill_*` (`cmd/desklet`) | `skills/desklet/SKILL.md` |
| `TestDocs_*` (`cmd/desklet`) | links and anchors in every doc, command examples, `docs/commands.md` and `docs/host.md` list every command, the README's copy of `docker-compose.yml` |
| `TestProtocol_*` (`internal/hostapi`, `internal/review`) | `docs/protocol.md` |
| `TestPrivacy_*` (`internal/runtimes`, `internal/netproxy`) | `PRIVACY.md` |

## Words

- **Runtime**: a coding agent the host can run; people see it as a "program".
- **Folder**: a local folder a person added to the host.
- **Run**: one start of a runtime on a folder for a task.
- **Separate copy**: a git worktree on a `desklet/…` branch, so the agent never touches the folder itself.
- **In place**: the run works in the folder itself.
- **Protection**: running the runtime inside the sandbox.
- **Network rule**: what a protected run may reach: `model`, `registries` or `open`.
- **Read list**: folders a person opens to protected runs for reading.
- **Gateway**: the host's local endpoint for the model vendor and Desklet's MCP.
- **Model key**: the runtime's vendor key, kept in the host directory and added by the gateway.

## Adding a runtime

Each built-in runtime has its own file in `internal/runtimes` (`claude.go`, `codex.go`, `gemini.go`) with a
`<name>Spec()` that returns its `runtimes.Spec`; `Builtin()` in `registry.go` lists them in order.

| Field | Meaning |
|---|---|
| `ID`, `Name` | The stable id and the name people see |
| `Program`, `VersionArgs`, `MinVersion` | The program to find on PATH and the oldest version accepted |
| `InstallPage` | The page `desklet setup` shows when the program is missing |
| `Adapter` | The ACP adapter npm package, locked in `internal/runtimes/adapters/<bin>` |
| `NativeArgs` | Arguments for a program that speaks ACP itself |
| `Ignore` | Program files the change scan leaves out |
| `HomeEnv`, `ExecutableEnv` | The variables that point the program at its home and the adapter at the program |
| `LoginArgs`, `SignedIn` | How to sign in and how to check it |
| `Plan` | A second sign-in that prints a token of the person's plan, and the kind of key it gives |
| `KeyName` | What `desklet setup` calls the key in its sign-in menu |
| `Prepare` | Settings written into the home before a run |
| `Modes`, `AskMode`, `DefaultMode` | The modes, the one for questions and the default |
| `PassEnv` | Variables passed through from the host |
| `Vendor`, `KeyEnv`, `KeyPrefixes` | The model upstream and routes, the key variables and key prefixes |
| `ModelPath` | The path after the forwarder's address in the program's model URL, such as Codex's `/v1` |
| `ChatGPT` | A ChatGPT plan as a second way to pay: its upstream, path and routes, the token URL and the client id |
| `ExtraDomains` | Other domains a protected run may reach |
| `Home` | The files the host owns in a protected program home |
| `ProtectedModes`, `ProtectedModeFixed`, `ProtectedEnv` | Modes and environment of a protected run |
| `PolicyRefuses` | Whether the managed policy forbids the mode |

Then extend `TestSpec_*` and `TestPrivacy_destinations`, list the vendor in `PRIVACY.md` and the runtime in
`docs/host.md` (Requirements, Programs, models and keys, Commands) and the README's key and login tables,
and add its id to `parse_args` in `install.sh`.
