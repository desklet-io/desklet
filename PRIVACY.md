# Privacy

This file says where the `desklet` command line tool and `desklet host` connect, what they send and where they keep
their files. What Desklet itself keeps, and for how long, is in the
[Desklet Privacy Policy](https://desklet.io/privacy).

## No telemetry

`desklet` has no telemetry, no analytics, no crash reports and no update checks. It never connects anywhere you did not
set up: the Desklet URL you use, and, when the host runs agents, the services in the table below. It never updates
itself: update it the way you installed it ([Updating](docs/install.md#updating)).

## Where they connect

| Destination | Who connects, and when | Why |
|---|---|---|
| `desklet.io` | the CLI and the host, always | Desklet: your desks, items and tasks, the host's state, runs and work logs, and the agents' tools. It is the default; `--server` (`DESKLET_SERVER`) sets another Desklet URL, and then only that one is used; `desklet receive` takes share links only for it |
| `desklet.page` | the CLI, for `desklet receive` with desklet.io | Desklet's share host: the 4-word code or the link's token goes there, and the shared items come back from it |
| File storage Desklet links to: *.r2.cloudflarestorage.com for desklet.io | the CLI and the host, for files | uploads and downloads go straight to file storage over HTTPS, through short-lived links Desklet gives; nothing but the file is sent |
| `api.anthropic.com` | the host, for Claude Code's protected runs and when you store a key | Claude Code's model calls, forwarded with the key stored on this computer; `desklet host login claude-code --key` checks the key there |
| `api.openai.com` | the host, for Codex's protected runs and when you store a key | Codex's model calls, forwarded with the key stored on this computer; `desklet host login codex --key` checks the key there, with one tiny paid call (a few tokens, not stored by OpenAI) that tells whether the account has credits |
| `chatgpt.com` | the host, for Codex's protected runs on a ChatGPT plan | Codex's model calls, forwarded with the ChatGPT sign-in that `desklet host login codex` stored on this computer; the host also reads the plan's Codex model list there |
| `auth.openai.com` | the host, for Codex's protected runs on a ChatGPT plan | renewing that sign-in a day before it expires, or once when ChatGPT turns it down; the renewed sign-in stays on this computer |
| `generativelanguage.googleapis.com` | the host, for Gemini CLI's protected runs and when you store a key | Gemini CLI's model calls, forwarded with the key stored on this computer; `desklet host login gemini --key` checks the key there |
| `registry.npmjs.org` | the host, outside any run | downloading the ACP adapter a program needs, at the version pinned in `desklet` (`npm ci` from the lockfile built into it), when the host directory doesn't hold that version yet |
| `registry.npmjs.org`, `registry.yarnpkg.com`, `pypi.org`, `files.pythonhosted.org`, `proxy.golang.org`, `sum.golang.org`, `crates.io`, `index.crates.io`, `static.crates.io`, `rubygems.org`, `repo.maven.apache.org`, `repo1.maven.org`, `plugins.gradle.org`, `github.com`, `codeload.github.com`, `objects.githubusercontent.com`, `raw.githubusercontent.com` | an agent in a protected run, only under the `registries` network rule | installing packages the agent's work needs. These hosts also accept uploads, such as `npm publish` or `git push`, so an agent can send what it reads in its folder to an account on them |
| Any public address | an agent in a protected run, only under the `open` network rule, or an unprotected run | whatever the agent's work needs |
| Your folder's git remotes | the host, when you deliver a change with a push or a pull request | `git push` of the branch you chose, as you, with this computer's own git sign-in (an ssh key or a credential helper) |
| GitHub, through the GitHub CLI | the host, when it checks the GitHub CLI's sign-in (at most every 10 minutes), when you deliver a change as a pull request, and every few minutes for 14 days after, until that pull request is merged or closed | `gh auth status`, then finding or opening the pull request with its title and description, as you, with `gh`'s own sign-in; afterwards only reads of that pull request (its state, checks, reviews and comments) and the failed checks' log |
| Your browser | the CLI and the host, when you log in, connect or sign a program in | `desklet login` and `desklet host connect` open Desklet's link; `desklet host login <program>` runs the program's own sign-in, which opens its vendor's page (Anthropic's `claude.ai` or `console.anthropic.com` for Claude Code, OpenAI's `auth.openai.com` for Codex, Google's `accounts.google.com` for Gemini CLI); in a terminal `desklet host login <program> --key` opens the page where the vendor issues the key (`platform.claude.com`, `platform.openai.com`, `aistudio.google.com`) and, for a Codex key whose account has no credits, OpenAI's billing page |

At an agent's request, its model vendor may fetch web pages, search the web or connect to remote MCP servers with its
own tools. Those connections come from the vendor, not from your computer, and the network rule does not cover them.

- An unprotected run's program talks to its vendor and anywhere else by itself, as it does without Desklet.
- Under protection the host turns off the programs' own extra traffic: Claude Code's non-essential traffic and auto
  updater, Codex's analytics, update check and plugins, and Gemini CLI's usage statistics. The network rule blocks
  anything else, and a blocked connection shows in the agent's work log.
- Protected runs reach the network only through the host. When you set `HTTPS_PROXY` or `HTTP_PROXY`, the CLI's and
  the host's connections go through that proxy.
- `install.sh` downloads the release from `github.com`; when `cosign` or `gh` is installed, they check the signature
  against Sigstore's trust root or the provenance through `api.github.com`. The installed `desklet` never does.

## What the CLI sends

- To log in, the OAuth device flow: the CLI asks Desklet for a code, and you confirm it in your browser. The CLI never
  sees your email or password.
- What you ask for: the desks, items, searches and tasks you list or read, and the share codes you receive.
- What you put: the notes, text, links and files you give `desklet put` and `desklet note`, the messages and outputs of
  `desklet tasks`, and the state and text of `desklet status`.
- With each request, a `desklet-cli/<version> (<os>; <arch>)` User-Agent and the access token.

## What the host sends

To Desklet:

- **The state:** this computer's name (its host name, or `--name`), the OS and its version, this `desklet`'s version,
  the programs it found with their versions, whether each is signed in and protected, whether you allowed agents with
  full access, the models and effort levels each offers and the name of the model its Default stands for, the
  protection kind (Seatbelt, bubblewrap or none), the network rule, and the folders you added with their labels,
  together with the empty `~/Desklet` the host adds for agents that work only with your desks. A folder under your home
  folder is sent as `~/…`.
- **The runs:** each run's state, its branch and status line, its usage, its permission requests and questions, and
  the agent's answer (its last message of the work).
- **Git:** the git version, whether the GitHub CLI is installed and signed in, and for a folder with separate copies its
  local branch names, the checked-out one and the remote's default branch. A separate copy's changes also carry each
  branch's commit, the branch the copy started from, and the name of its remote and whether it is on GitHub (never its
  URL).
- **Deliveries:** each step's result (the commit, whether the merge was a fast-forward, the pull request's link and
  number) or its error and the files it names, and for a merge that conflicts, the conflicted files' paths and the
  three versions (the common base, the target's and the copy's) of each text file up to 1 MiB.
- **Pull requests Desklet opened:** whenever one changes, until it is merged or closed or for 14 days, its state,
  whether its checks pass and the failed checks' names, the review decision and who asked for changes, whether it
  has conflicts, new review comments with their authors' GitHub names, and the last 8 KiB of the failed checks' log.
- **Per the agent's work log setting** ("What Desklet shows"):

  | Setting | The agent's activity | Changed files and signals | Diff | Report |
  |---|---|---|---|---|
  | Everything it does (`full`) | yes: its messages, tool calls with their commands and output, plans and usage | yes | yes | yes |
  | Only the result (`report`) | no | yes | no | yes |
  | Nothing (`off`) | no | only the signals' kinds and levels, no paths | no | no |

  For a separate copy, the host also sends how many files changed, so Desklet can ask you to apply them.
- **Redaction:** keys and tokens in common formats found in the diff, the tool calls and their output, and permission
  requests are cut to their first 4 characters, and a file like `.env` or a private key is listed without its lines.
  Redaction matches known patterns, so it can miss a secret.
- **The agents' tool calls:** an agent reaches Desklet only through the host, which signs its calls with the host's
  connection. The agent never gets a Desklet token.

To the program's vendor: a protected run's model calls, which hold what the agent reads and writes, forwarded with the
key stored on this computer, or for Codex with the ChatGPT sign-in stored here; the sign-in never enters the run. An
unprotected run's program sends its model calls itself.
A protected run's first prompt names the folders on its `PATH` hidden from it and the programs in them, and a host
started with `--host-dir` adds that folder to each command; a path under your home is written in `~/…` form, any other
in full. They reach the vendor too, and Desklet only when the agent writes one into a message, such as its question
asking you to open a folder.

From Claude Code's own `settings.json` (in `$CLAUDE_CONFIG_DIR`, else `~/.claude`) the host reads only `model` and
`effortLevel`, never changes that file, and gives them to the agents' runs so that Default follows your choice.

## What the host does not send

- The agent's reasoning: the host drops it from everything it sends to Desklet.
- Your environment variables and the keys stored on this computer: the host does not send them. If an agent puts one
  in its work, redaction cuts the common key formats as above, but it can miss some, and the agent's own messages are
  not redacted.
- Folders you did not add (other than the host's own `~/Desklet`), and programs outside the built-in list. An
  agent's work log can still show what it read elsewhere, such as a folder on the read list.
- Your user name (paths under your home folder are sent as `~/…`; a folder outside it is sent with its full path). The
  computer's name is sent and may include your name; `--name` sets another.
- Your hardware: no serial numbers, no hardware ids, no list of devices.

## Where they keep their files

| What | macOS and Linux | Windows |
|---|---|---|
| The CLI's credentials (`credentials.json` and its lock) | `~/.config/desklet` (`$XDG_CONFIG_HOME/desklet` when set) | `%USERPROFILE%\.config\desklet` |
| The host directory: its connection, config, run records, the folder each agent session last worked in, deliveries in progress, the programs' keys and sign-ins, adapters, review data and logs | `~/.desklet/host` | `%LocalAppData%\Desklet\host` |
| The login service `desklet host install` adds | macOS: `~/Library/LaunchAgents/io.desklet.host.plist`; Linux: `~/.config/systemd/user/desklet-host.service` | the scheduled task `Desklet Host` |
| Separate copies of a git folder | `.desklet/worktrees/<task>` inside the folder | the same |
| The folder for agents that work only with your desks | `~/Desklet` | `%USERPROFILE%\Desklet` |

Both directories are readable only by your user. `--config-dir` (`DESKLET_CONFIG_DIR`) and `--host-dir`
(`DESKLET_HOST_DIR`) move them. `desklet host uninstall` removes the login service; deleting the two directories
removes everything else. A run's program output in `logs/runs/` is removed after 7 days.

## How to check

- `desklet host doctor` prints what this computer and its agents connect to for your configuration (apart from the
  git remotes and GitHub a delivery reaches), which programs
  have keys stored, and what agents may reach under the network rule.
- `desklet --debug <command>` logs each request the CLI makes: method, host, path, status and duration.
- The code: the destinations come from the runtime files in `internal/runtimes` (the vendors),
  `internal/runtimes/adapters.go` (the npm registry) and `internal/netproxy/rules.go` (the network rules); the state
  report from `internal/host`; the work log settings and redaction from `internal/review`; and the event filter that
  drops reasoning from `internal/acp`. Tests fail when the table above and the code differ.
