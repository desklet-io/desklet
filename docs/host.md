# Running agents on your computer

`desklet host` lets Desklet run coding agents on your computer. Write a task on a desk, and the host starts Claude Code,
Codex or Gemini CLI in a project folder you picked. You don't need a terminal open. The agent's work log and questions
reach you in Desklet, and it puts its results on the desk.

The host opens no port to the network. It only connects out, and every destination is in [PRIVACY.md](../PRIVACY.md).
It's part of `desklet`, so install it any way from [Installation](../README.md#installation).

## Requirements

| What | Needs |
|---|---|
| macOS | nothing extra: the sandbox is Seatbelt |
| Linux and WSL 2 | bubblewrap ([Linux](#linux)); systemd with a user session, to start when you log in; on WSL 2, [one setting](#windows) to keep running |
| Native Windows and WSL 1 | no sandbox ([Windows](#windows)) |
| Claude Code (`claude`) | 2.1.303 or newer |
| Codex (`codex`) | 0.160.1 or newer |
| Gemini CLI (`gemini`) | 0.65.0 or newer |
| Node.js with npm | 22 or newer, for Claude Code and Codex: their adapters run on it |
| git | 2.43 or newer, to run agents in a git folder |
| GitHub CLI (`gh`) | signed in, only for pull requests |

`desklet host status` tells you when a program is too old or its adapter is missing.

## Setting up

```bash
curl -fsSL https://raw.githubusercontent.com/desklet-io/desklet/master/install.sh | sh -s -- setup claude-code
```

This line installs `desklet` and runs `desklet setup claude-code`. With `desklet` already installed, run
`desklet setup` yourself; for another agent, use `codex` or `gemini`. For a container, follow
[Run in Docker](../README.md#run-in-docker). On Windows, read [Windows](#windows) first.

Setup first checks protection and the login service, and prints the commands to run when one is missing. Then it goes
through three steps, skipping what is already done, so run it again to repair or finish a setup:

1. **Connect.** It connects again only when this computer was signed out, or when `--server` names another server.
2. **Start** the host now and whenever you log in. It installs the login service again when its program file, its
   `PATH` or the running version changed, and keeps your `--max-runs` and `--keep-awake`. That restarts the host, so it
   asks first when agents are working. On a Mac, the first install turns `--keep-awake` on. A host that already runs
   without a login service stays as it is.
3. **The program.** It names a missing program or Node.js with the page to get it from, then signs you in.

It never turns protection off and never allows unprotected runs by itself. With `--full-access`, it first asks whether
to allow [agents with full access](#full-access) and saves your yes once the computer is connected. Then it signs you in
to the program itself, which those agents use instead of a stored key. It asks questions, so it needs a terminal.

Then add the projects agents may work in, with `desklet host folder add`. The guide
[Run agents safely](https://desklet.io/agent/safety) says what each step keeps safe.

### The separate commands

The same steps one by one, for a server, a container or a computer with no login service:

```bash
desklet host connect                           # a page opens: type the code shown here, click Connect
desklet host doctor                            # protection must be on
desklet host folder add ~/projects/my-app      # a project agents may work in
desklet host login claude-code --key           # paste an API key, or the token from claude setup-token
desklet host install                           # starts the host now and whenever you log in
desklet host status                            # shows it running and connected
```

The logins for Codex and Gemini CLI are in [Model keys](#model-keys). Without a login service, keep `desklet host run`
running instead of `desklet host install`.

### Good to know

- Run `desklet host doctor` after any change: it checks protection and names each problem with its fix
  ([Doctor](#doctor)).
- `desklet host connect` prints a code that you type on the page it opens. Never type a code someone else gave you.
- Connecting to a server other than desklet.io, your login's or the one this computer already uses asks you to type
  its host name, so it needs a terminal.
- `desklet host connect` and every start of the host add an empty `~/Desklet` when it isn't in the list, for agents that
  work only with your desks: in Desklet it shows as **Only your desks**. With no project, skip
  `desklet host folder add`. A `~/Desklet` that isn't in the list and already holds files, or is inside a git
  repository, stays as it is and isn't added. It can't be removed from the list, and the host makes it again when an
  agent works there and it is gone.
- An agent in `~/Desklet` works with your desks, notes and knowledge bases. When a task needs files on your computer, it
  asks you for a folder. Pick one in Desklet, and the agent goes on with the same task there.
- When you delete or move a project folder, the host stops reporting it within a minute, and Desklet moves its agents to
  `~/Desklet`. An agent with [full access](#full-access) isn't moved: pick another folder for it. A folder on a disk
  you unplugged stays in the list.
- **Add → Agent…** in Desklet's header also opens **Add an agent**. Its **More settings** hold the agent's model and
  effort and who can give it tasks.
- If the agent needs package downloads or a toolchain outside its folder, see [The network rule](#the-network-rule)
  and [The read list](#the-read-list).

## Programs, models and keys

The host uses the programs you installed:

- Claude Code and Codex talk to the host through an ACP (Agent Client Protocol) adapter, `claude-agent-acp` or
  `codex-acp`. The host installs the version pinned in `desklet` into the host directory with `npm ci`, checking every
  package against its recorded hash, with install scripts off. An adapter on your `PATH` isn't used.
- Under protection that install runs in a sandbox of its own: it writes only its folder and the npm cache, and reaches
  only the npm registry.
- Each program keeps its settings for the host in the host directory, never in your own `~/.claude`, `~/.codex` or
  `~/.gemini`.
- A protected run gets a program home for its task, with the task's conversations for its follow-ups and questions.
  The caches its tools leave there are removed once the run and its processes are gone.
- A task with no run for 30 days loses its conversations, and so do the least recently used ones once these homes pass
  10 GB together. That task's next run starts a new session. Unprotected runs take tasks only from you and share one
  home per program.

You pick each agent's model and effort in Desklet, from the lists your computer reports. To get those lists, the host
starts each program once without a prompt, and again whenever the program, the host, its sign-in or your protection
setting changes. It does that only for a program it would let run an agent. While you allow
[full access](#full-access), it also starts a protected program once without the sandbox, for those agents' lists.
A new model or effort applies from the agent's next start.

A Claude Code agent on **Default** runs the model and effort you set for Claude Code yourself on that computer: the
host reads `model` and `effortLevel` from your Claude Code `settings.json` (in `$CLAUDE_CONFIG_DIR`, else `~/.claude`),
nothing else, and never writes to it. The pickers in Desklet name it, for example "Default (Opus 5.5)".

### Model keys

A protected run never gets the program's model key. The host keeps the key in the host directory, readable only by
your user. The program sends its model calls to the host, which adds the key and forwards the call to the vendor
(Anthropic for Claude Code, OpenAI for Codex, Google for Gemini CLI). The run sees a placeholder, so even an agent told
to show its key has nothing to show.

```bash
desklet host login claude-code --key           # an Anthropic API key, or a token from claude setup-token
desklet host login codex                       # your ChatGPT plan
desklet host login codex --key                 # an OpenAI API key, without a plan
desklet host login gemini --key                # a Gemini API key
desklet host login codex --key --remove        # deletes it
```

- The host checks a key with the vendor before it stores it. In a terminal it first opens the page where the vendor
  issues the key, then reads the key without showing it; it also reads one from stdin.
- For Codex the check also makes one tiny paid call (a few tokens, not stored by OpenAI) to see whether the account
  has credits. A key with none is still stored, and the command opens the billing page. A protected run that meets an
  empty account fails with that page.
- Under protection a program runs only with a stored key, even for your own tasks, except Codex on a ChatGPT plan
  (below). A sign-in made with `desklet host login <program>` is otherwise used only by unprotected runs.
- A Claude plan works under protection through a token from `claude setup-token`, if its terms allow it. A Google
  sign-in for Gemini CLI doesn't: use an API key.

### Codex on a ChatGPT plan

`desklet host login codex` signs Codex in with your ChatGPT plan (Plus, Pro, Business), if your plan's terms allow it;
protected runs then use the plan's limits instead of paying per use. Where no browser opens, such as in Docker, add
`-- --device-auth` and type the code on the page it prints. The sign-in stays where Codex keeps it in the host
directory, outside every sandbox. A protected run still holds only a placeholder: the host sends its model calls to
`chatgpt.com` with the sign-in and renews the sign-in at `auth.openai.com` a day before it expires. `desklet host login`
and `desklet host status` name your plan; Desklet only learns that the plan is ready.

- With both a sign-in and a key, an agent uses the plan unless its "Pays with" setting in Desklet says API key. A way
  you chose is never swapped for the other: a missing one stops the run with the command that fixes it.
- When the plan's limit runs out the task waits for the reset and continues on its own; the host never switches to
  your key. A plan without Codex fails with a line that points to `--key`.
- When ChatGPT turns the sign-in down, the run asks you to sign in again with `desklet host login codex`.

## Protection

By default every run gets a sandbox of its own: Seatbelt on macOS, bubblewrap on Linux and WSL 2. Native Windows and WSL 1 have
none, so agents there run unprotected and take tasks only from you.

The sandbox lets an agent change only its folder and reach the network only through the host. What it keeps from the
agent, and what it doesn't protect you from, is in the [threat model in SECURITY.md](../SECURITY.md#threat-model).
Read it before people you share a desk with give tasks to an agent on your computer, and review what an agent changed
before you run it.

Protection is on by default. When the self-test passes, the host tells Desklet each program is protected. Only then can
an agent take tasks from people you share a desk with. `desklet host protection` shows the state, and
`desklet host protection off` and `desklet host protection on` change it. With protection off, agents take tasks only
from you.

You can only loosen these settings on the computer itself. Nothing Desklet sends can widen a sandbox. Desklet can start
an agent without one only after you allow [full access](#full-access) here, and only for your own tasks.

### Working on its own

Under protection, an agent can run commands and change files in its folder without asking you before each step. You
review what it changed before you put it in. Each agent has a **How it works** setting, either **On its own** or
**Asks me first**, and the program decides which ones it can have:

- **Codex** always works on its own, tasks from people you share a desk with included: it runs in its full-access mode,
  and the sandbox is the boundary.
- **Gemini CLI** always asks you before each step.
- **Claude Code** can do either. A new agent starts on **On its own** only in the most restricted setup, a folder that
  works in [separate copies](#separate-copies) or the empty `~/Desklet`, under the `model` network rule. A folder that
  works in place, or the `registries` or `open` rule, starts on **Asks me first**. A task from a person you share a
  desk with always asks you, and Claude Code still asks for its own safety checks. In the most restricted setup, a
  request on your own task offers **Let it work without asking**: it allows the request and switches the agent to
  **On its own** for the rest of that run and every later task.

Without protection every agent asks you before each step.

On a Mac, the host honors Claude Code's managed policy. When
`/Library/Application Support/ClaudeCode/managed-settings.json`, a file in its `managed-settings.d/` or the
`com.anthropic.claudecode` managed preferences set `permissions.disableBypassPermissionsMode` to `"disable"`, the agent
asks before each step. So does a run that can't work on its own for another reason, such as a host running as root, and
the work log says so.

### The network rule

| Rule | Agents may reach |
|---|---|
| `model` (default) | only their model, through the host |
| `registries` | also the package registries |
| `open` | any public address |

Under `model`, tools that run at the vendor, such as web search, still reach the internet for the agent. Claude Code's
web fetch downloads the page on your computer, so under `model` and `registries` the host turns it off, and the agent
reads a public page through Desklet's `read_page` instead: Desklet's servers download it and return its text. The
registries are npm, Yarn, PyPI, Go modules, crates.io, RubyGems, Maven Central, Gradle plugins and GitHub downloads.
They accept uploads too, to any account.

Change the rule with `desklet host protection network <rule>`. Choosing `open` asks you first. A blocked connection
shows in the agent's work log as "Blocked a connection to <host>", and the task's conversation names the blocked sites.
The review then asks for an in-depth look, so the task waits for you unless its Tasks region's **Check results** is
**Never**. Git over SSH doesn't work in a run, so use HTTPS or push yourself.

### The read list

A run sees only the system and the programs it starts. On macOS the data and settings of Homebrew services stay hidden.
Add a folder under them to the read list to open it. A toolchain in your home folder, such as the tools mise installs
or `~/go`, needs a line on the read list:

```bash
desklet host protection read add ~/.local/share/mise/installs
desklet host protection read remove ~/.local/share/mise/installs
```

You rarely need to guess the folder. An agent is told which folders on its `PATH` are hidden from it. When a task needs
one of those programs, it asks you in Desklet with the command to run, in a block with a copy button. Run it in a
terminal on this computer and answer. A waiting agent starts again on the same conversation with your next message to
it, once the host has checked the new settings, and its work log says so; the same holds after `read remove` or a new
network rule. New runs get the folder when they start. If you say no, the agent finishes without
the program and says what it didn't check.

Some folders can't be opened this way. mise, asdf and pyenv shims and `~/.volta/bin` start a tool that finds its data
in your home folder, and an agent's home is its own. Nor can a folder whose programs are links to programs elsewhere,
such as `~/.local/bin` from pipx or `uv tool`. rustup's `cargo` and `rustc` in `~/.cargo/bin` work the same way;
the programs `cargo install` puts there do work once `~/.cargo/bin` is on the read list. Agents run these tools only
when the service's `PATH` holds the installs' own folders (with mise, `mise activate` rather than shims): re-install
the service after changing your `PATH`, then add the installs folder `desklet host doctor` names.

Agents only read these folders. The host refuses your home folder as a whole, the folders of keys and credentials
(`~/.ssh`, `~/.aws`, `~/.config/gh`, `~/Library/Keychains`, …), your own `~/.claude`, `~/.codex` and `~/.gemini`, and
Desklet's own folders. Inside a listed folder, credential files (`.npmrc`, `.netrc`, `.git-credentials`, Cargo's
`credentials.toml`, …) stay hidden.

### Doctor

`desklet host doctor` runs a fresh protection self-test. It prints what your computer and its agents connect to
(apart from the git remotes and GitHub a delivery reaches), the
programs with their keys, the read list, the programs agents can't run, git, GitHub CLI and the push sign-in the
service sees (an ssh agent with keys or a credential helper), and each problem with its fix. It also starts each
protected program once, only to read its version, and names one that can't start in the sandbox. It exits with 1 when
protection is unavailable. On Linux the service sees the systemd user manager's environment, not your terminal's: to
push over ssh, run `systemctl --user import-environment SSH_AUTH_SOCK` after each login, or use a credential helper.

The programs agents can't run come from the `PATH` the service gives its agents, or from your terminal's when the
service isn't installed, and doctor says which. They are grouped by folder, one line each, with the command that opens
it; a shim folder's line says it works only from your own terminal.

## Linux

```bash
sudo apt install bubblewrap
```

Ubuntu 24.04 and newer stop programs from making user namespaces, which bubblewrap needs. Doctor names the fix, an
AppArmor profile that allows them to `/usr/bin/bwrap` only:

```bash
printf 'abi <abi/4.0>,\ninclude <tunables/global>\nprofile bwrap /usr/bin/bwrap flags=(unconfined) {\n  userns,\n  include if exists <local/bwrap>\n}\n' \
  | sudo tee /etc/apparmor.d/bwrap-userns
sudo apparmor_parser -r /etc/apparmor.d/bwrap-userns
```

The profile lets any program on the computer make user namespaces through bubblewrap, as on Linux systems without
the restriction ([SECURITY.md](../SECURITY.md#what-it-does-not-protect-from)).

## Full access

An agent changes only its folder unless you choose **Can change any of my files** when you add it in Desklet, under
More settings → **Access to your computer**. This computer refuses such an agent's work until you allow it here, once:

```bash
desklet host allow-full-access                 # says what such an agent can reach, then asks
desklet host allow-full-access --off           # takes it back
```

- Such an agent runs without the sandbox even where protection is on, and uses the program's own sign-in
  (`desklet host login <program>`), not a stored key.
- It takes tasks only from you and asks before each step.
- It needs a folder of its own. The host refuses it in a folder, or a separate copy, where an agent that changes only
  its folder has worked: that agent could leave agent settings there (`.claude/`, `.codex/`, `.gemini/`), which the
  program would then run outside the sandbox without asking.
- [The network rule](#the-network-rule) doesn't apply to it: it can connect anywhere.
- It can read and change any file your user can: the stored model keys and sign-ins, other agents' files and Desklet's
  own settings, this permission and the protection of your other agents included.
- Someone who takes over your Desklet account could start one and answer its questions.
- `--off` stops new runs, not one that is already working.

This is separate from `desklet host allow-unprotected`, which lets every agent start where protection is off or fails.
Neither one stands in for the other. Both belong to this computer's connection: connecting it to another account, or as
a new computer, takes both back and says how to allow them again.

## Windows

Run the host inside WSL 2, where it uses bubblewrap as on Linux.

Windows stops WSL, and the host with it, soon after you close the last WSL window. To keep agents working:

1. In PowerShell, open the settings file, and let Notepad create it if it asks: `notepad "$env:USERPROFILE\.wslconfig"`
2. Add these lines and save. If the file already has a `[general]` section, add only the second line to it:

   ```ini
   [general]
   instanceIdleTimeout=-1
   ```

3. Run `wsl --shutdown`, then open WSL again.

This keeps all of WSL running, not only Desklet. After you restart Windows, open WSL once: the host starts with it.

Native Windows and WSL 1 have no sandbox. Agents there start only after `desklet host allow-unprotected` (`--off` takes
it back), and they take tasks only from you, never from a person you shared a desk with. An unprotected agent can read
and change any file your user can, including the host's own files and its connection. The same switch lets agents run on
any computer where protection is off or fails, with the same rule.

The host still refuses folders that hold your system, your home folder as a whole, the settings and keys of your
programs (`~/.ssh`, `~/.config`, `~/Library`, …) and the root of a drive, cloud drives included.

## Separate copies

A git folder works in separate copies. Each task gets its own copy of the folder, a git worktree in
`.desklet/worktrees/<task>` on a branch `desklet/<task title>-<id>`, and your folder stays as it is while the agent
works. The folder must be the top of a git repository with at least one commit. Its `.desklet` must not be a link,
and the host starts no protected agent in a folder where it is. A folder outside git, or one added with `--in-place`,
works in place: the agent changes the folder itself.

By default the copy is made from the folder as it is: its branch starts at your last commit, and your uncommitted
changes and new files are in it as uncommitted files, so the review shows only the agent's changes. Ignored files, such
as `.env` or `node_modules`, aren't copied unless `.desklet/copy.toml` names them
([What a copy carries](#what-a-copy-carries)). When the uncommitted files can't be copied (too many or too large, or a
sparse checkout), the copy is made from the last commit and the work log says so. The host never commits on its own:
the state of your folder it compares against stays in the host directory, and nothing but a delivery you start adds a
commit or an object of your files to your repository. **Start from** on a task picks a branch instead: the copy is made
at that branch's last commit, without your uncommitted files. A folder holds at most 20 copies, and a new copy needs
free space for its files plus 2 GB. Otherwise the task fails and says what's missing.

The agent is told to stay on its branch. When it checks out another branch in the copy or moves its branch anyway, the
host puts the copy back on the task's branch after that turn, where it left it, and the work log says so; the other
branch stays free to check out in your folder.

When a run changed files in the copy, the agent asks you in Desklet: "I've changed N files, but I haven't touched
<folder> yet. Want me to put them in?" Then you pick:

- a delivery commits the reviewed changes and merges them into a branch, and may push it and open a pull request
  ([Delivering](#delivering));
- **Apply without commit** brings exactly the reviewed changes into your folder, uncommitted, all or nothing, and
  stages them for your next commit. Your commits, your staged changes, your own uncommitted edits and HEAD stay as they
  are; a file you had also edited stays unstaged, and Desklet names it;
- **Discard** drops the changes.

If you changed the same lines since, or saved a file **Apply without commit** writes while it runs, nothing is put in
and Desklet names the files in conflict. The host refuses changes to `.git`, `.desklet`, submodules, `.gitmodules` and
`.lfsconfig`. It also refuses a copy that changed after the review, an ignored file of yours in the way, and a file
that doesn't read back as reviewed once written.

After any choice, the host removes the copy and its `desklet/…` branch, whatever the copy has checked out. A message
to the task makes a fresh copy at the same place. A copy whose run changed nothing is removed when the run ends, so a
plain question leaves nothing behind.

A folder that works in place runs one task at a time, whatever the agent's **Tasks at once**. Its review shows every
change made in the folder while that run worked, yours included.

### What a copy carries

A project that needs its installed dependencies or a test settings file names them in `.desklet/copy.toml`:

```toml
link = ["node_modules", ".venv"]
copy = [".env.test"]
```

- `link` puts a link to the folder's own directory into the copy. Under protection it is read-only: the agent can read
  it, but a tool that writes there, such as a cache in `node_modules/.vite`, fails. The agent may replace the link with
  a folder of its own, for example to install again. Without protection, a write through the link changes your
  folder.
- `copy` copies a file into the copy.
- The host reads the file from the commit the copy starts from (with your uncommitted changes), so an agent can't
  change what the next copy carries. When the agent resolves a merge's conflicts, it reads the file from the branch
  you merge into, never from the branch being merged.
- Each entry must be a path inside the folder that git ignores, not a link and not through one. Key and credential
  files (`.npmrc`, `*.pem` and the like), files that run code (`.envrc`, `Makefile`) and agent settings are refused;
  `.env` files are allowed.
- At most 20 entries, and at most 50 MiB copied per copy. A copy that already has an entry keeps what is there. The
  file itself is at most 64 KiB, with only the `link` and `copy` keys.
- The work log names each entry left out, with the reason. The links and copied files are never part of the review,
  a delivery or **Apply without commit**.

## Delivering

The task offers **Commit and merge** into the branch you pick, or into a new branch you name, and under
**Other ways to deliver** also **Commit, merge and push** and **Commit, push and open pull request**. The agent
proposes the commit message and the branch; you can edit both. The host does the work itself, outside the sandbox, as
you, and never runs a git hook:

- **Commit:** one commit of exactly the reviewed changes, on top of the commit the copy started from, with the
  folder's `user.name` and `user.email`, signed when the folder's git config signs commits. Your uncommitted files
  never go into it; when they overlap the agent's change, the host names them and commits nothing. A change to
  `.git`, `.desklet`, `.gitmodules`, `.lfsconfig` or a submodule is never committed.
- **Merge:** into the branch checked out in your folder by default, when the changes started from it. A fast-forward
  when it can, otherwise a merge commit named after the commit's subject (`Merge "<subject>" into <branch>`), never
  after the task's own branch. A branch made from another base is refused, since the merge would also bring
  its other commits. The branch moves only from the commit the host read, so a branch that moved meanwhile stops the
  merge. When the branch is checked out in your folder, its files are updated too, or the merge stops and names the
  files you edited that the change touches.
- **Push:** the branch, to its upstream or to the folder's remote, with your computer's own git sign-in: an ssh agent
  with keys, or a credential helper. A push is never forced. A first push creates the remote branch, only when none
  of that name is there, and sets it as the upstream. A folder that uses Git LFS needs `git-lfs`.
- **Pull request:** the pushed branch into the base you pick, through `gh` with its own sign-in; an open one is reused.
  Only remotes on github.com, and only within one remote.

Each folder has a delivery limit, set only on this computer:
`desklet host folder deliver <path|label> none|merge|push|pr`. Each value allows the ones before it: `merge` allows
**Commit and merge**, `push` adds **Commit, merge and push**, `pr` (the default) adds the pull request, and `none`
allows nothing. The host checks the limit each time it starts a delivery, so a delivery above it fails with the command
that allows it, and changes nothing. The task shows those actions disabled, with the same command.

`desklet host doctor` checks git, `gh` and the push sign-in the service sees ([Doctor](#doctor)). A step that fails
says why in the task, and trying again goes on from that step; so does the host after a restart.

A merge that conflicts changes no branch. Desklet shows the conflicting files: **Resolve myself** in the browser, or
**Let the agent resolve** in the copy, where its change set shows only its resolution and the task's branch stays
where it was until the merge. Either way the branch moves only while both sides are as they were. With more than 50
conflicting files the merge stops and names them; merge those by hand.

After Desklet opens a pull request, the host keeps an eye on it every few minutes with read-only `gh` calls and tells
Desklet when its checks fail, a reviewer asks for changes or comments, or it has conflicts. Desklet then tells you, or,
for an agent set to **Fix it on its own** in Settings, starts a new attempt from the pull request's latest commit,
fetched from the remote. You review that attempt as usual, and delivering it pushes a new commit to the same pull
request, never forced. A conflict is only told: **Resolve** asks the agent to prepare a merge of the base branch, and
you resolve it as any conflict. Desklet never merges a pull request. The watch stops once the pull request is merged or
closed, or after 14 days.

A task can also merge a branch into another one, with no commit. Once that branch is merged, Desklet offers to delete
it. The host deletes it only when you agree, only while it is still where it was when merged, still merged and checked
out nowhere. The branch on the remote stays. Apart from the copies' own `desklet/…` branches, the host never deletes a
branch by itself.

## Review

When the agent finishes, the host works out what changed and sends Desklet the diff. It also tells you how closely to
look at it: quick, careful or in depth. How it keeps an agent from faking those changes is in
[Trusting what you review](../SECURITY.md#trusting-what-you-review).

Then the host asks the same agent session for a report: what was asked, what was done and how. Desklet's tools are off
while it writes. After 10 minutes the host stops waiting, and a missing or broken reply makes the report say "Summary
unavailable" but keep the changes. A run that changed nothing, put no result and had no remark to answer gets no
report. In a task's copy, files count only when this attempt changed something since the previous one ended. So a
follow-up such as "push it" gets its answer in the thread and no new report.

The agent's answer to you is its last message of the work, and it shows in the task's thread. A finished task asks for
no decision unless the agent changed files in a separate copy (a delivery, **Apply without commit** or **Discard**,
which ends the task) or its queue asks for one. Write a message to the task to go on with the same agent session. That
also reopens a finished task.

Ask about any line in the review, and the question goes back to the same agent session, under the same protection. The
host turns down every permission request it makes while it answers. If the session can't be reopened, the question
fails instead of going to an agent that didn't see the work.

The review rules of a git folder live in `.desklet/review.toml`. The host reads them from the commit the run started
from (in a separate copy, from your folder as it was, so your uncommitted edits count); when the agent resolves a
merge's conflicts, from the branch you merge into. An agent can't loosen the rules of its own review, and changing the
file is itself a reason to review in depth:

```toml
[critical]
paths = ["app/payments/**", "db/migrations/**"]

[flows.checkout]
paths = ["app/payments/**", "src/store/cart.ts"]
critical = true
```

A folder outside git keeps its rules on your computer. `desklet host folder rules ~/notes rules.toml` checks and stores
them, and `desklet host folder rules ~/notes` prints them. With or without rules, the host flags database migrations,
dependency manifests and lockfiles, files that run code later (git hooks, CI, editor tasks, Dockerfiles, Makefiles,
direnv), agent instruction files and anything that looks like a secret. The format, the built-in patterns, the signals
and the report schema are in [docs/protocol.md](protocol.md).

## Running at login

`desklet host install` starts the host now and whenever you log in: a launchd agent on macOS, a systemd user unit on
Linux, a scheduled task on Windows. On Windows the host's console window flashes once at logon. `desklet host uninstall`
stops that and keeps the connection and the folders. `desklet host run` runs the host in the foreground until Ctrl+C.

Both take `--max-runs`, how many agents work at once (2 by default, 1 to 20), and `--keep-awake`. `--host-dir`
(`DESKLET_HOST_DIR`) moves the host directory.

Agents stop when your computer sleeps. When it wakes, or after a restart, the host picks the task up where the agent
left off, up to 3 times until you write; a task whose computer stays away for 12 hours stops. A run that was waiting
for your answer keeps waiting, and your reply continues it. When a program runs out of its vendor's usage, the task
waits until the limit resets and then goes on by itself, or you click **Continue now**. `--keep-awake` keeps a Mac
from idle sleep while an agent works, though closing the lid still puts it to sleep. On Linux and Windows, set the
power settings yourself. To run the host on an always-on server, use the container image ([server.md](server.md)).

## Commands

| Command | Does |
|---|---|
| `desklet setup [<program>] [--full-access] [--name=…] [--no-browser]` | runs the steps of [Setting up](#setting-up) in one go |
| `desklet host connect [--name=…] [--no-browser] [--force]` | connects your computer; you type the code it prints |
| `desklet host protection [on\|off [--yes]]` | shows protection, or turns it on or off |
| `desklet host protection network <model\|registries\|open> [--yes]` | sets what agents may connect to |
| `desklet host protection read <add\|remove> <path>` | lets every agent here read a folder |
| `desklet host doctor` | checks protection and what agents connect to |
| `desklet host allow-unprotected [--yes] [--off]` | lets unprotected agents run, for your tasks only |
| `desklet host allow-full-access [--yes] [--off]` | lets agents that can change any of your files run, for your tasks only |
| `desklet host folder add <path> [--label=…] [--in-place]` | lets agents work in a folder |
| `desklet host folder remove <path\|label>` | stops agents from using a folder; `~/Desklet` stays |
| `desklet host folder list` | lists the folders, each in a "separate copy" or "in place" |
| `desklet host folder rules <path\|label> [<file>] [--clear]` | shows, sets or clears a non-git folder's rules |
| `desklet host folder deliver <path\|label> <none\|merge\|push\|pr>` | sets how far Desklet may deliver a git folder's changes |
| `desklet host login <claude-code\|codex\|gemini> --key [--remove]` | stores a program's key for protected runs |
| `desklet host login <claude-code\|codex\|gemini> [-- args…]` | signs a program in for unprotected runs and agents with full access; for `codex` also the ChatGPT plan that protected runs use |
| `desklet host install [--max-runs=N] [--keep-awake]` | starts the host now and at login |
| `desklet host uninstall` | stops starting it at login |
| `desklet host reset-identity` | removes a connection copied from another computer; keeps folders and keys |
| `desklet host run [--max-runs=N] [--keep-awake]` | runs the host in the foreground |
| `desklet host status` | shows the connection, programs, folders and runs |
| `desklet host logs [-f] [-n N] [--run=run_…]` | prints the host's log or one run's log |

You can add at most 50 folders. The host refuses a folder that your `PATH` runs programs from, and the folder `desklet`
itself is in. You can't remove a folder while an agent is working in it or its changes are waiting for you.
**Settings → Computers** in Desklet removes folders too, while your computer is online. `desklet host logs` removes
control characters from what it prints.

## Do and don't

Do:

- give each agent one project folder, with git, so each task works in a separate copy (not `--in-place`);
- keep protection on, and run `desklet host doctor` after any change;
- give tasks yourself unless you choose otherwise;
- read the report before you deliver or apply the changes, and read the changes when it says "Review in depth";
- review what an agent changed before you run it;
- answer a permission request only when you understand it.

Don't:

- add your home folder, a cloud drive or a folder with credentials. The host refuses most of them; keep `.env` files,
  keys and passwords out of the rest;
- add a folder with your files to the read list, even when an agent asks. Allow only a toolchain folder, the one the
  agent named: every agent on this computer reads what you add, including agents on tasks from people you share a
  desk with;
- add a folder that your `PATH` runs programs from, such as `~/bin`. The host refuses it, because an agent there could
  replace the programs the host runs;
- keep keys in your shell's environment while an agent works on a Mac, where a run can read other processes'
  environment;
- run an agent in its own "skip permissions" mode outside the host's protection;
- let guests give tasks to an agent that sees desks or folders you haven't shared with them;
- paste keys or passwords into notes or tasks;
- check out or push the `desklet/…` branches yourself: they are the copies' own;
- install skills or plugins for your agents from sources you don't know;
- share the host directory, or run the host as another user. A copy of it on a second computer connects as the first:
  the newer process wins, the older one stops, and Desklet says "Another computer is signed in as this one" in
  Settings. Run `desklet host reset-identity` on the one that shouldn't be, then `desklet host connect` there, and
  restart the host on the one that should;
- connect a computer that other people use under your account;
- leave an agent you connected yourself running with full access to your computer.

## What the host keeps

Everything the host keeps is in `~/.desklet/host` (`%LocalAppData%\Desklet\host` on Windows), readable only by your
user. The full list of its files, and of the few outside it, is in
[PRIVACY.md](../PRIVACY.md#where-they-keep-their-files).

Older ACP adapter versions stay in `adapters/` inside the host directory. Delete that folder while no agent runs to free
the space, and the host installs the current one again.

To stop using the host on your computer, run `desklet host uninstall` and delete the host directory
([Uninstalling](install.md#uninstalling)). `desklet logout` doesn't touch the host's connection.
