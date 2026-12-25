# Security

## Reporting a vulnerability

Please report security issues privately, not in a public issue:

- through GitHub: [report a vulnerability](https://github.com/desklet-io/desklet/security/advisories/new);
- or by email to security@desklet.io, if you do not have a GitHub account.

Include what you can:

- the output of `desklet version` and the operating system;
- the steps to reproduce, or a proof of concept;
- what an attacker gains, and what they need first;
- whether you want to be credited, and under which name.

## What we answer and when

- We aim to acknowledge a report within 3 business days.
- We aim to send an assessment within 10 business days: whether we confirm the issue, and how severe we think it
  is.
- For high and critical issues we aim to ship a fix or a mitigation within 30 days.
- We publish a GitHub security advisory with the fix and credit you in it, unless you decline.

These are goals, not promises.

Please give us the time to ship a fix before you disclose the issue. If we miss these times, tell us, and we will agree
on a disclosure date with you.

## Supported versions

Only the latest release gets security fixes. Update it the way you installed it
([Updating](docs/install.md#updating)).

## Scope

- the `desklet` command line tool in this repository;
- `desklet host`: the sandboxes it builds for agents, the local gateway, the key forwarder, the network rule, the review
  of an agent's changes, applying them to your folder and delivering them: commits, merges, pushes and pull requests;
- `install.sh`;
- the release pipeline: the workflows, the signatures, the provenance and the packages it publishes.

Issues in the Desklet service at desklet.io are welcome too, by email to security@desklet.io.

## Threat model

`desklet host` runs AI agents on your computer, on tasks that may come from other people. This section says what it
protects, from whom, and where the protection ends. It describes how the host is built to work. A bug can break any of
it, and the software comes with no warranty ([LICENSE](LICENSE)).

### What it protects

- your files outside the folder an agent works in, and the folder's `.git` and `.desklet`;
- your credentials: SSH keys, cloud and package registry credentials, the Keychain on macOS;
- the model keys you store with `desklet host login <program> --key`, and the ChatGPT sign-in that
  `desklet host login codex` stores;
- the host's Desklet tokens, which act as this computer;
- your Desklet account against a computer you did not mean to connect: a computer joins it only when you type the code
  its terminal prints on Desklet's page, the page shows where and when the request came from, and every new or
  reconnected computer sends you an email and a notification;
- this computer's connection: a refresh reply lost on the way never disconnects it. When someone uses a copy of its
  refresh token after it, Desklet signs the computer out and keeps its agents, and `desklet host connect` connects it
  again as itself. A second process with a copy of its connection is refused and stops;
- what Desklet shows you: names, paths, commands and request titles from a computer or an agent reach the web app
  without control or bidi-override characters, so text cannot pose as other text.

### Who can act on the computer

- **You.** What you run yourself, outside an agent's run, has your user's rights, as without Desklet.
- **Your Desklet account.** Whoever can act as you on Desklet can give your agents tasks and deliver changes you
  reviewed, within the limits in [Desklet enforces the rules](#desklet-enforces-the-rules).
- **The agent.** The agent program, its adapter or a package it installs may act against you.
- **Other people's text.** A task, a message or a file from a person you share a desk with may try to make the agent
  read your secrets, send them away or plant something that runs later.
- **The network.** The host opens no port to the network: it keeps one outbound connection to Desklet, reaches the
  model vendors over HTTPS, reaches the npm registry to install an adapter, reaches your git remotes and GitHub when
  you deliver a change and GitHub to check the GitHub CLI's sign-in, and its local gateway listens only on `127.0.0.1`,
  with no TCP port at all for a bubblewrap run on Linux.
- **A fake binary.** See [Release integrity](#release-integrity).

### Desklet enforces the rules

Desklet never takes the host's word for what an agent may do. The host's tokens act only as this computer: on the
Host API, and on Desklet's tools only as the agent of a run the computer holds, with that agent's desks and mode and
only on the run's own task. An agent
cannot delete anything on a desk through any interface. Desklet lets an agent take tasks from other people only while
the computer reports it protected, and moves it back to "only from you" when a report says it is not.

Desklet can make the host do only these things, each a command of a fixed kind
([docs/protocol.md](docs/protocol.md#sync-and-commands)):

- start and stop runs, and pass a person's messages, answers and questions to them (`start`, `cancel`, `message`,
  `answer`, `ask`);
- bring a separate copy's reviewed change into your folder uncommitted, or drop it, as you chose (`apply`,
  `discard`);
- deliver that change as you chose (`deliver`): commit, move a branch, update the files of a checked-out branch, push
  and open a pull request; and delete a merged branch on your request (`delete_branch`);
- remove a folder from its list, never add one (`remove`).

Within these limits:

- a delivery acts only on a copy the host holds, and commits only the tree you reviewed, from objects it checked;
- a delivery above the folder's limit (`desklet host folder deliver`, set only on your computer) fails before any
  step: `merge` allows a merge, `push` also a push, `pr` (the default) also a pull request, `none` nothing;
- branch names must be valid git branch names under `refs/heads/`; `desklet/…` branches are never a target, never
  pushed and never deleted this way;
- a branch moves only from the commit the host read, a push is never forced, and a first push creates a remote branch
  only when none of that name is there;
- `delete_branch` deletes only a local branch that is still at the commit Desklet names, merged into another branch
  it names and checked out nowhere, never a remote one, and only while the folder's limit allows a merge;
- `start_branch` on a task names a branch the folder must already have; the copy starts at its last commit;
- no git hook runs, commit messages go on stdin and pull request descriptions as a file, and `git` and `gh` come only
  from `PATH` folders outside the folders you add.

A folder is named by an id the host must already have, a program by a name from the host's built-in list, and the
task, messages and answers reach the agent only as text. The network rule, the read list, protection
on or off and the yes to full access are set only on this computer. Nothing from Desklet widens a sandbox. A start can
name an agent that runs without one, and the host refuses it unless you ran `desklet host allow-full-access` here and
the work is yours.

### Protection per platform

| Computer | Sandbox | Who may give tasks |
|---|---|---|
| macOS | Seatbelt (`sandbox-exec`) with a profile written for each run | you, and people you share a desk with |
| Linux, WSL 2 included | bubblewrap: own mounts, process and network namespaces | you, and people you share a desk with |
| native Windows, WSL 1 | none | only you, after `desklet host allow-unprotected` |

Inside the sandbox an agent reads and writes only its folder (or its separate copy), its temp folder and its program's
settings for its task. Each task gets its own copy of the program's settings, and a run that starts with text from other
people gets a different copy from one only you wrote to, so a run never reads another task's conversations or changes
the instructions another task's program loads. It reads the system, the programs it runs and the folders on the read
list, never the folders of keys and credentials or the host's own files. On macOS the data and settings of Homebrew
services (`var` and `etc` under `/opt/homebrew` and `/usr/local`) stay closed too, except TLS certificates and git's own
settings. It cannot change `.git/config`, the files it includes, `.git/hooks`, `.git/info`, `.git/shallow`, the `.git`
entry or `.desklet`, so it cannot plant a hook that git runs later outside the sandbox. Nor can it put a `HEAD` at the
root of its folder or copy, which next to a broken `.git` would make git read the folder itself as a repository with
settings of the agent's choosing; the host's own git never reads a repository it was not pointed at that way. Desklet
never commits or applies its change to `.gitmodules` or `.lfsconfig`, which git and Git LFS read outside the sandbox.
The host itself runs git, bubblewrap and the agent programs only from `PATH` folders outside the folders you add and
outside the host directory, so a program an agent puts in a folder never runs outside the sandbox. An agent program's
adapter comes from the host's own pinned install, never from `PATH`. On macOS it cannot reach the Keychain, Spotlight,
other apps or your terminal; on Linux it cannot reach D-Bus, systemd or the terminal it was started from.

The host checks protection with a self-test before it reports a program protected, and `desklet host doctor` runs it
again on demand. When the sandbox fails to start, the run fails; it never falls back to running unprotected. A
program whose self-test fails counts as unprotected, so it runs only after `desklet host allow-unprotected`, and only
your tasks. An agent you gave full access runs without the sandbox by your choice and needs its own permission
([What it does not protect from](#what-it-does-not-protect-from)).

### The network rule

A protected run reaches the network only through its own proxy in the host, never a private, local or loopback
address of its own choosing:

- `model` (the default): only its model vendor, through the key forwarder. Tools that run at the vendor, such as web
  search and the vendor's remote connectors, still reach the internet for the agent, and an agent can use them to send
  what it reads to an address it picks. A tool that downloads on the computer, such as Claude Code's web fetch, goes
  through the proxy and is blocked, and the host turns Claude Code's web fetch off. The agent reads a web page through
  Desklet's `read_page` tool: Desklet's servers fetch the page, refuse private, local and metadata addresses and
  redirects to them, and return its text. The address it reads can carry what the agent read, like a web search
  query, within a per-run and a daily page limit, and every address shows in the work log;
- `registries`: also the package registries listed in [PRIVACY.md](PRIVACY.md). They accept uploads too (`npm publish`,
  `git push` to `github.com`), so under this rule an agent can send what it reads in its folder to an account on them;
- `open`: any public address, your router's own public address included, so services you forward into your network are
  reachable too.

Under `model` and `registries` a connection must give the servers the name it gave the proxy: an encrypted one must be
TLS that names that site in the clear, without an encrypted hello, and plain HTTP goes only as a proxy request for it.

A refused connection shows in the agent's work log. The proxy serves only its own run: every request must carry a
secret the host gives that run alone, and on Linux the proxy is also a socket in a folder only the host can open.

### Credentials

- A protected run never sees the model key. It sends its model calls to the host's local forwarder, which adds the key
  and passes only the vendor's model routes.
- A protected run never sees the ChatGPT sign-in either: the forwarder adds its token and the host renews it outside
  the sandbox.
- A run never gets a Desklet token. Its Desklet tools go through the host's local gateway on `127.0.0.1`, at a secret
  address of its own that works only while the run lasts and only on that run's own port, which no other run's sandbox
  can reach; the gateway refuses requests from web pages and adds the host's token itself. A bubblewrap run on Linux
  reaches it only through a socket in a folder only the host can open, with no TCP port for other users to try.
- The host's tokens, the stored keys and the ChatGPT sign-in are files readable only by your user, which no sandbox
  can read.
- They stay in those files, not in the OS keychain: the macOS keychain gives an item added by the `security` tool to
  any program of your user without a prompt, and the Linux Secret Service and the Windows Credential Manager give
  theirs to any program of your user too, so a keychain would stop no one the file does not.
- Pushes and pull requests use your own sign-ins: your ssh agent or git credential helper, and `gh`'s login. The host
  uses them outside the sandbox and only for a delivery; no protected run ever gets them, and an agent's own `git push`
  from a protected run has no credentials to use. An unprotected run has your user's access, as without Desklet.

### Trusting what you review

The host computes the changes itself, outside the sandbox: from git objects it checks against their hashes and an index
of its own, and it shows and applies only the objects it has checked and copied into its own store, or from a snapshot
for a folder outside git. It reads the review rules from the commit the run started from, or from the branch you merge
into when an agent resolves a merge's conflicts, so neither an agent nor a branch you merge can loosen the rules of the
review. Before it checks git's files and reads the changes, it stops the agent's processes so nothing
changes underneath. On macOS, when it cannot stop all of them, it says so and does not apply that run's changes. **Apply
without commit** puts exactly the reviewed changes into your folder, or nothing. A delivery's commit holds exactly the
reviewed tree; a merge commit holds what `git merge-tree` computed, or your resolution from the browser applied only to
the conflicting files, and a resolution is used only while both branches are as they were.

### What it does not protect from

- **Whoever can act as you on Desklet:** they can deliver a reviewed change of yours, so they can push to your
  remotes and open pull requests as you, within the limits above and the folder's delivery limit.
- **Code the agent wrote, run later by you:** a build script, a test, a package script, an editor task, a dependency it
  added. Review the changes before you run them.
- **What the model vendor receives:** a task and what the agent reads go to the vendor, as with any use of the program.
- **Secrets the agent can read:** the host redacts secret-looking text in the diff it sends to Desklet, but an agent
  that can read a secret in its folder can still put it into a desk item, a message or its report.
- **Files in system folders:** a run reads `/usr`, `/etc` and `/opt` on Linux, and `/usr` and Homebrew's programs
  on macOS, because the programs it starts need them. Keep databases and secrets of your own out of them, or make
  them readable only by another user.
- **Unprotected agents:** an agent on native Windows, in WSL 1, with protection off or with a failed self-test can read
  and change any file your user can, the host's own files and its connection among them. Such an agent takes tasks only
  from you, as Desklet says who wrote them, so anyone who can act as you on Desklet can give it work.
- **Agents with full access:** after `desklet host allow-full-access`, an agent set in Desklet to change any of your
  files runs without a sandbox, even where protection is on. It takes tasks only from you and asks before each step.
  - Someone who takes over your Desklet account can start such an agent and answer its questions.
  - The network rule doesn't apply to it: it can connect anywhere, and no blocked connection shows in its work log.
  - It runs as you: after an allowed step it can read the stored model keys and sign-ins, change other agents' files and
    change the host's own settings, protection and this permission included, so it weakens the protected agents on the
    same computer.
  - `desklet host allow-full-access --off` stops new runs, not one that is already working.
  - The host does not start it in a folder where a protected agent has worked, because that agent could leave agent
    settings there that run outside the sandbox. It counts work from this version on, and a protected agent that
    starts in the folder while the full-access one is already working there is not stopped: keep their folders apart.
- **Linux folders outside git:** the agent can run `git init` there and add hooks. The host removes the redirect files
  it can see after the run and reports them.
- **A `HEAD` at a folder's root, on Linux:** bubblewrap cannot block a file that does not exist yet, so an agent can put
  one at the root of its folder. The host removes it after the run and reports it; while the run lasts, git commands
  you run in that folder may read the folder itself as a repository with the agent's settings.
- **Repositories the agent creates:** a nested repository or a submodule it adds or changes can carry settings that
  git and editors run when you work in it, and `git status` in the folder runs them for a submodule. In a separate copy
  this stays inside the copy, so review the changes in Desklet, not inside the copy. On Linux a separate copy can move
  the branches of other copies running at the same time.
- **Two agents at once in a folder that works in place, on Linux with an old bubblewrap:** bubblewrap 0.9 (the
  version in Ubuntu 24.04) follows a link at the place where it mounts a folder. When two agents work in the same
  folder in place at the same time, one can swap a folder inside `.git` for a link while the other's sandbox
  starts, and so widen that sandbox. Use a git folder with separate copies, give a folder that works in place one
  task at a time, or update bubblewrap to 0.12.0 or newer.
- **Ubuntu's user namespace restriction:** Ubuntu 24.04 and newer stop programs from making user namespaces, which
  narrows the kernel code a program can reach. The AppArmor profile `desklet host doctor` names lifts that for
  bubblewrap only, so any program on the computer can again make user namespaces through `/usr/bin/bwrap`, as on Linux
  systems without the restriction. What an agent runs stays inside the sandbox either way.
- **The shared object store:** an agent writes new objects into the shared `.git/objects`. The sandbox keeps the
  existing packs and `.git/objects/info` read-only, and on macOS the existing loose objects too; on Linux the agent can
  still replace a loose object. When the run ends, and after each question an agent answers, the host checks every
  object, pack and cache file it added or changed, moves the ones that fail the check to `.git/desklet-removed`, and
  says so in the review or the answer. While the run lasts, git commands you run in the folder may read a forged
  object.
- **Ignored dependency and cache folders:** when the agent works in the folder itself, the review counts the files it
  changed in ignored folders such as `node_modules`, `.venv` or `build` but does not show them, and it does not report
  ignored files it deleted. Reinstall dependencies before you run code after such a run.
- **The folder's agent settings:** `.claude/`, `.codex/` and `.gemini/` are part of the folder, so the agent may change
  them, and they take effect the next time you run the program yourself. "Always allow" on a permission request may be
  remembered there too. Under protection Claude Code may run in `bypassPermissions` and Codex runs in its full-access
  mode: the sandbox is the boundary, not the program's permission prompts.
- **Git filters:** when the host reads, applies or merges the changes, git runs the clean and smudge filters and merge
  drivers your own git config defines (git-lfs and the like) outside the sandbox. Git takes the attributes that select
  them from the task's base commit, never from a `.gitattributes` the agent wrote, so an agent cannot point your
  filters at a path of its choice. Older git ignores where the host tells it to take them from, so the host starts
  no agent in a git folder with git older than 2.43.
- **Native Windows:** the host cannot stop the agent's processes while it reads the changes, so a process the agent
  left running could change files after the review was computed.
- **Another process of your own user:** programs you run can read the host's files, the stored keys among them, and
  call the local gateway while a run lasts. On macOS an agent can read the arguments and environment of your other
  programs, so keep secrets out of the environment of programs that run while an agent works. A run's gateway and model
  addresses are among them: a program outside the sandbox can use them while the run lasts, though another run's
  sandbox cannot reach them.
- **An agent that kills Desklet's supervisor on macOS:** each protected run on macOS starts under a small Desklet
  process inside its sandbox, which pauses and ends every process of the run, detached ones included. An agent can
  kill that process; Desklet then says it could not stop the run's processes, does not apply that run's separate
  copy, and a process the agent detached can keep running inside the sandbox until you log out or restart.
- **Processes that outlive their run on macOS:** a process that escapes after killing that supervisor runs until you
  log out or restart. Desklet keeps that run's copy and temp folder until the Mac restarts, and cannot apply or remove
  the copy before then.
- **Bugs in macOS itself:** the sandbox allows a program to create, rename and remove files and links inside its folder
  and its temp folder, so a program can still hit bugs in macOS: one that swaps folders and links while they are being
  removed can hang the whole Mac.

## Triage

### A real finding

A real finding lets one of those in [Who can act on the computer](#who-can-act-on-the-computer) do more than the
threat model says: reach a file, a credential or an address it closes, make the host act outside its limits, or make
what you review differ from what is applied or delivered. A bug in a limit that
[What it does not protect from](#what-it-does-not-protect-from) already names is not new, unless it reaches further
than that section says.

### Intended, not vulnerabilities

- an unprotected run (native Windows, WSL 1, protection off, a failed self-test) has your user's rights;
- an agent can read, write and delete anything in its folder or its separate copy, and in its temp folder;
- under the `open` rule an agent reaches any public address, and under `registries` it can upload to the registries;
- under the `model` rule the vendor's own tools, such as web search, reach the internet for the agent, and
  `read_page` fetches any public page it names;
- whoever can act as you on Desklet can give your agents tasks and deliver your reviewed changes within the folder's
  delivery limit;
- a program you run yourself as your user can read the host's files and call its local gateway;
- an agent changes the agent settings in its folder (`.claude/`, `.codex/`, `.gemini/`), which apply when you run the
  program yourself.

### Severity

Severity follows what the reporter must already hold:

| The reporter needs | Severity, when the finding breaks the threat model |
|---|---|
| nothing, or a position on the network | critical |
| only text on a desk you share, or a page an agent reads | high |
| an agent program or a package that acts against you, inside a protected run | high |
| your Desklet account, or another user's account on the computer | medium |
| a rare setup (an old system tool, one platform version) or only stopping your own host | low |
| your own user account on the computer, or a case listed above | not a vulnerability |

## Release integrity

Every release is built by the `release.yml` workflow of this repository. The checksums are signed with Sigstore, every
archive, package and binary carries GitHub build provenance, and the macOS binaries are signed and notarized by Apple.
See [Verifying a download](docs/verifying.md) for how to check a file before you run it.

A release is published only after a maintainer approves the run, and the repository is set up so that its files and
its tag are not changed after it is published. `install.sh` also checks the signature or the provenance itself when
`cosign` or a signed-in `gh` is installed.
