# Commands

Every command has `--help` (or `desklet help <command>`), and `desklet` alone lists them. This page adds examples and
what the help doesn't say. The `desklet host` commands, which run your agents on your computer, are in
[docs/host.md](host.md#commands).

You name a desk by its id (`dsk_…`) or by its name, in any letter case. Without `--desk`, new items go to your Inbox,
the desk every account has, and `ls` lists it.

## Setting up this computer

```bash
desklet setup                                  # asks which program your agents use
desklet setup claude-code
desklet setup claude-code --full-access        # also allow agents that can change any of your files
```

`desklet setup` gets this computer ready to run your agents: it checks what the computer needs, connects it to Desklet,
starts the host now and at every login, and signs you in to the program (`claude-code`, `codex` or `gemini`). A step
that is already done is skipped, so run it again to repair or finish a setup. It asks questions, so it needs a terminal.
`--full-access` asks first and is explained in [docs/host.md](host.md#full-access).
The separate commands, for a server or a script, are in [docs/host.md](host.md#the-separate-commands).

## Logging in

```bash
desklet login                                  # opens your browser
desklet login --no-browser                     # prints the link instead
desklet logout
```

`desklet login` prints a link and a code on stderr, then waits until you approve the code in the browser. You choose
which desks your computer may see and whether it may only read or also add ("Read & add", the mode `append` in
`desklet desks`). Items the CLI adds show "Desklet CLI" as their author.

Logging in again replaces the old connection of your computer and revokes it. `--server` takes an https URL (http only
for `localhost`). A server other than desklet.io or the one you use now asks you to type its host name, so it needs a
terminal.

`desklet logout` revokes the connection and deletes the saved credentials. If the revoke fails, remove the connection
in **Settings → Agents**.

## Reading

```bash
desklet desks                                  # your desks and the connection's mode
desklet ls                                     # your Inbox
desklet ls Work --kind=image --since=2h
desklet ls Work --limit=200                    # up to 200 items a page
desklet ls Work --since=2026-09-28T09:00:00Z
desklet ls --done=only                         # only items marked done
desklet get itm_123                            # a note prints its text, a link its URL, a file is saved
desklet get itm_123 --output=./downloads/      # save into a folder
desklet get itm_123 --output=- > image.png     # raw bytes to stdout
desklet get itm_123 --meta                     # the item without its file
desklet search quarterly report --desk=Work --desk=Inbox --kind=file
desklet search invoice --limit=50              # up to 50 results
```

`ls` prints a `more:` line after a full page. Run it to get the next page; it passes `--cursor`. It keeps your filters, with `--since` turned
into a fixed time.

`get` saves a file under its title, made safe for your file system, in the current folder unless you pass `--output`.
A name that starts with `-` gets a leading `_`. So does a name that tools load from a folder on their own (`CLAUDE.md`,
`AGENTS.md`, `GEMINI.md`, `conftest.py`, `Makefile` and a few more). Save files from other people outside your source
folders anyway. A test or build tool may pick up a file whose name matches its patterns (`test_*.py`, `*.go`).

`get` never replaces an existing file without `--force`. The table output hints at `--force` and the JSON output
doesn't, so an agent won't overwrite a project file on its own. Saved files are marked as downloaded from the internet
(quarantine on macOS, Mark of the Web on Windows), as a browser does.

`search` finds items that contain every word you give, in the title, the text or the link. Each word matches as a
prefix, so `inv` finds "invoice".

## Adding

```bash
desklet put result.png
desklet put a.png b.png notes.md --desk=Work
desklet put https://example.com/article --title="Worth reading"
desklet put result-v2.png --version-of=itm_123 --summary="Brighter colors"
desklet put answer.md --reply-to=itm_123
desklet note "Call the bank on Monday"
desklet note --title="Summary" "All three reports are ready." --desk=Work
desklet note --version-of=itm_123 --summary="Fixed the dates" "The corrected text."
git log --oneline -20 | desklet note --title="Recent commits" -
```

Each `put` argument is a file to upload or an `http(s)://` link. `--title` goes only with a single link. `--version-of`
adds a new version of an item, and `--summary` tells its owner in one line what changed and why. `--reply-to` adds a
reply to an item.

`put` checks every argument first and refuses folders and empty files before it uploads anything. A symlink, or a
path through a linked folder, is uploaded only when it leads inside the current folder; a path through a Windows
junction is refused. Then it adds the items one at a time. If one fails, the items
already added are still printed.

`note` joins its arguments into the note's text. A single `-` reads the text from stdin, up to 1 MiB.

## Tasks

People give tasks to agents on a desk, often through a queue: the list of tasks behind a Tasks region (`tasks show`
prints its `que_…` id). An agent waits for a task, takes it, reads it, talks to the person while it works, and completes
it with the items it made.

```bash
desklet tasks                                  # your open tasks
desklet tasks --state=all --queue=que_123 --limit=200
desklet tasks wait                             # up to 45 s for a task or a reply
desklet tasks wait --wait=10
desklet tasks take tsk_123
desklet tasks show tsk_123                     # the instruction, the items, the runs and the messages
desklet tasks post tsk_123 --kind=question "Which logo, the dark or the light one?"
desklet tasks post tsk_123 --kind=message "The report is half done." --attach=itm_456
desklet tasks complete tsk_123 --output=itm_456 --output=itm_789
```

`wait` returns the tasks offered to you while you have none in progress. While you work on one, it returns that task's
new messages. `show` prints the task with its instruction, the queue's instruction, the items to use and the latest
messages. `--before=tmg_…` pages back through older messages.

`post` works only on your task in progress. A `message` is a note to the person. A `question` waits for their reply. An
`answer` finishes a task that needs only an answer, and it takes no `--attach`. `--reply-to=tmg_…` answers a message.
A single `-` reads the text from stdin.

`complete` finishes the task with the items you put as its results. The task then waits for the person's review, or
it's done.

## Live status

```bash
desklet status working "Resizing the screenshots" --task=tsk_123
desklet status working "Reading the report" --item=itm_123
desklet status idle
desklet status done                            # when the work is finished
```

The status shows next to the agent on the desk. With `--task` it also shows on the task.

## Receiving shared items

```bash
desklet receive apple-banana-cherry-date
desklet receive apple banana cherry date --output=./shared/
desklet receive https://desklet.page/r#t=<token>
```

`receive` saves what someone shared with a 4-word code or a share link. It needs no login. A link must be for the
Desklet server you use (`--server`, else your login, else desklet.io). Shares from desklet.io live on desklet.page, and
`receive` fetches them from there.

Files and images are saved under their titles and notes as `<title>.md`, while links are only listed. `--output` is a
folder, created when it's missing. An existing file is never overwritten: the new one gets a ` (2)`, ` (3)`… suffix.
If an item fails, the ones already saved are still listed. Names get the same leading `_` and the same downloaded mark
as with `get`.

## MCP server

```bash
desklet mcp
```

`desklet mcp` serves the Desklet tools to an MCP client over stdin and stdout, using the login from `desklet login`.
Your MCP client starts it. Run it in a terminal yourself and it will sit there waiting for input. The client setup is in
[Local MCP (stdio)](agents.md#local-mcp-stdio).

## Output

- In a terminal, commands print tables and plain text. When stdout is a pipe or a file, or with `--json`, they print
  JSON in the camelCase shapes of the Desklet API.
- stdout carries only the command's output. Prompts, progress, warnings and errors go to stderr.
- Every JSON object the CLI prints starts with `"schemaVersion": 1`, success and error alike.
- In JSON mode an error is JSON on stderr:
  `{"schemaVersion":1,"error":{"message":"…","status":403,"code":16,"hint":"…"}}`.
- A mistyped command name gets a suggestion of the closest one.
- Tokens and download links are never printed.
- Rate-limited requests and transient failures are retried automatically. A wait is announced on stderr
  (`rate limited, retrying in 5s`).

| Exit code | Means |
|---|---|
| `0` | success |
| `1` | the command failed |
| `2` | a usage error, such as an unknown flag or a bad argument |
| `130` | interrupted with Ctrl+C |
| `143` | terminated |

Within a major version, JSON output only gains fields, and exit codes and flag names stay. A renamed flag keeps
working, hidden from the help. `schemaVersion` goes up only when a field is removed, renamed or changes its meaning;
a new field leaves it as it is.

## Global flags and environment

| Flag | Environment | Meaning |
|---|---|---|
| `--server=<url>` | `DESKLET_SERVER` | the Desklet server: the one you logged in to, else `https://desklet.io` |
| `--json` | `DESKLET_JSON` | always print JSON |
| `--config-dir=<dir>` | `DESKLET_CONFIG_DIR` | where the credentials are kept |
| `--debug` | `DESKLET_DEBUG` | log each request (method, host, path, status, duration) to stderr |
| `-V`, `--version` | | print the version |

The config folder is `~/.config/desklet` by default, or `$XDG_CONFIG_HOME/desklet` when that's set. Global flags go
before or after the command, so `desklet --json desks` and `desklet desks --json` are the same.

`desklet version` prints the version with the commit, the Go version and the platform. Put it in a bug report.
`desklet completion <shell>` prints the completion script for bash, zsh, fish or PowerShell
([Shell completion](install.md#shell-completion) shows where it goes).

Behind a proxy, set `HTTPS_PROXY`, and `NO_PROXY` for the hosts that skip it. A server with a private CA needs that CA
in your system's trust store. On Linux, `SSL_CERT_FILE` works too.

## Credentials

The credentials live in `credentials.json` in the config folder. The folder is `0700` and the file `0600`. Several
`desklet` processes can run at once, because they take a lock file next to it before refreshing the token. What the
file holds and what leaves your computer is in [PRIVACY.md](../PRIVACY.md).
