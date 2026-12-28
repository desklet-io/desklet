<p align="center">
  <a href="https://desklet.io"><img src="docs/assets/desklet-logo.svg" alt="Desklet" width="96" height="96"></a>
</p>

<h1 align="center">desklet</h1>

<p align="center">
  <strong>The command line for <a href="https://desklet.io">Desklet</a>, and a host that runs your coding agents<br>
  on your own computer, in a sandbox by default.</strong>
</p>

<p align="center">
  <a href="https://github.com/desklet-io/desklet/actions/workflows/ci.yml"><img src="https://github.com/desklet-io/desklet/actions/workflows/ci.yml/badge.svg?branch=master" alt="CI"></a>
  <a href="https://github.com/desklet-io/desklet/releases/latest"><img src="https://img.shields.io/github/v/release/desklet-io/desklet?sort=semver&color=blue" alt="Latest release"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/desklet-io/desklet" alt="Go version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="MIT license"></a>
  <a href="docs/verifying.md"><img src="https://img.shields.io/badge/releases-signed%20%C2%B7%20attested%20%C2%B7%20notarized-2ea44f" alt="Signed, attested and notarized releases"></a>
  <a href="PRIVACY.md"><img src="https://img.shields.io/badge/telemetry-none-2ea44f" alt="No telemetry"></a>
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="#run-in-docker">Docker</a> ·
  <a href="#installation">Install</a> ·
  <a href="#documentation">Docs</a> ·
  <a href="https://github.com/desklet-io/desklet/releases">Releases</a> ·
  <a href="https://desklet.io">desklet.io</a>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/changes-dark.webp">
    <img src="docs/assets/changes-light.webp" width="900" alt="A Desklet desk: Claude Code changed a Go
      project in a separate copy on a MacBook, the person reads the diff, leaves a note on a line and chooses whether to
      commit and merge">
  </picture>
</p>

---

[Desklet](https://desklet.io) is a shared desk for you and your agents. You put screenshots, files, notes and links on
a desk. Your agent picks up what it needs and puts its work back, or Desklet starts the agent for you in the
project you picked, in a sandbox by default.

## What your agent can do

- **Read and search** the notes, files, images and links on the desks you allow.
- **Add** its results as new notes, files and links.
- **Propose edits.** A changed note or file arrives as a new version with a one-line reason; you accept or decline it.
- **Work on tasks.** It takes them, asks you questions, shows its live status and hands in the result.
- **Never delete.** No command or tool lets it.

## Get started

You need a Desklet account: [desklet.io](https://desklet.io), 14 days free, no card. Every plan, the trial included,
can run agents ([pricing](https://desklet.io/pricing)). Then pick your way in; each works on its own:

| You want | Start here |
|---|---|
| to start your own agent (Claude Code, Codex, Cursor…) and let it use your desks | [Quick start](#quick-start) |
| to give tasks at desklet.io and have Desklet run the agent in Docker, in a sandbox | [Run in Docker](#run-in-docker) |
| the same, with the agent running on this computer | one line: [Running agents on your computer](#running-agents-on-your-computer) |

## Quick start

```bash
brew install --cask desklet-io/tap/desklet
desklet login                          # opens your browser: approve, and pick the desks it may see and add to
desklet desks                          # lists those desks: the CLI works
npx skills add desklet-io/desklet      # in your project (needs Node.js)
```

`skills add` adds the Desklet skill, a file of instructions that teaches your agent the `desklet` commands. Put a
screenshot on one of the desks you picked at login, at desklet.io, then ask your agent:

> Take the screenshot I put on Desklet and tell me what you'd change.

If your agent runs commands in a sandbox (Codex does by default), let `desklet` reach the network:
[Agents in a sandbox](docs/agents.md#agents-in-a-sandbox).

Prefer MCP? Remote MCP at `https://desklet.io/mcp` needs nothing installed: [docs/agents.md](docs/agents.md).
Windows and Linux packages: [Installation](#installation).

## Run in Docker

Desklet starts the agent for you: you write a task at desklet.io, and the agent does it in this container, in a
sandbox, in your project folder. Desklet itself stays at desklet.io; the container only runs the agents. You need
Docker with Compose 2.17 or newer.

**1. Get a key for the agent's model.** You pay the vendor for the model, not Desklet.

| Agent | Key | Where to get it |
|---|---|---|
| Claude Code | a token from your Claude Pro or Max plan (if its terms allow it), or an Anthropic API key | step 3 shows the token; [Claude Console → API keys](https://platform.claude.com/settings/keys) |
| Codex | your ChatGPT plan (if its terms allow it), or an OpenAI API key | step 3 signs in with the plan; [platform.openai.com/api-keys](https://platform.openai.com/api-keys) |
| Gemini CLI | a Gemini API key | [aistudio.google.com/apikey](https://aistudio.google.com/apikey) |

Not sure? Use an Anthropic API key, billed per use: the compose file already installs Claude Code. Gemini CLI needs an
API key; a Google sign-in won't work.

**2. Start it.** Download the file:

```bash
mkdir desklet && cd desklet
curl -fsSLO https://raw.githubusercontent.com/desklet-io/desklet/master/docker-compose.yml
```

Before the first start, edit two lines in it if needed: `~/projects:/work` mounts your projects folder (it must
exist), and `npm install -g …` installs Claude Code (add `@openai/codex` or `@google/gemini-cli` there for the
others). On Ubuntu or Debian, also set up AppArmor as in [Keep protection on](docs/server.md#keep-protection-on).
Then:

```bash
docker compose up -d
```

The first start takes a few minutes; then `docker compose ps` shows it running. After a later edit of the file, run
`docker compose up -d --build`. The `security_opt` lines let the sandbox start inside the container; every agent run
is still sandboxed.

<details>
<summary><code>docker-compose.yml</code></summary>

```yaml
services:
  desklet:
    build:
      dockerfile_inline: |
        FROM ghcr.io/desklet-io/desklet:latest
        USER root
        RUN npm install -g @anthropic-ai/claude-code   # add @openai/codex or @google/gemini-cli
        USER desklet
    restart: unless-stopped
    security_opt:                  # lets the sandbox work inside the container
      - seccomp=unconfined
      - systempaths=unconfined
    volumes:
      - desklet:/home/desklet      # the connection, the keys and the settings
      - ~/projects:/work           # your projects folder

volumes:
  desklet:
```

</details>

**3. Connect it, once.** In the `desklet` folder (`desklet` twice: the service, then the command):

```bash
docker compose exec desklet desklet host connect --no-browser --name=docker   # open the link, type the code, Connect
docker compose exec desklet desklet host doctor                               # protection must be on
docker compose exec desklet desklet host folder add /work/my-app              # my-app: a project in ~/projects
docker compose exec desklet claude setup-token                                # only with a Claude plan: copy the token
docker compose exec desklet desklet host login claude-code --key              # paste the key or the token
```

For another agent, run its login instead of the last two lines, after `docker compose exec desklet`:

| Agent | Login |
|---|---|
| Claude Code (API key or plan token) | `desklet host login claude-code --key` |
| Codex with a ChatGPT plan | `desklet host login codex -- --device-auth` (open the link, type the code) |
| Codex with an API key | `desklet host login codex --key` |
| Gemini CLI | `desklet host login gemini --key` |

- `host login` stores the model key; it isn't your Desklet login. The key isn't shown as you type, and it stays in the
  container: Desklet never gets it.
- Use a git project: the agent works in a separate copy, and nothing reaches your files until you choose. In a folder
  without git it changes the files directly. On Linux, files the agents write belong to user id 1000.
- Once connected, **docker** shows in **Settings → Computers** at desklet.io.

**4. Add the agent and give it a task.** At desklet.io, open **Settings → Agents → Add an agent**, pick **Claude Code**
and **Desklet runs it for you**, then the computer **docker**, the folder **my-app** and the desks it may see. Then open
any desk, click **New** and write what you want done as a note. On that note, click **Task** and pick **Claude Code ·
new region**: it adds a Tasks region (a panel on the desk) and opens the task there, with the note attached. Send the
task: its progress and the report appear in that region. When it's done, choose what happens to the changes.

It restarts with Docker; `docker compose down` stops it. To open pull requests, sign the GitHub CLI in once with
`docker compose exec desklet gh auth login` and choose HTTPS. Running it on a server: [docs/server.md](docs/server.md).

## Installation

To run agents on this computer, one line installs `desklet` and sets it up:
[Running agents on your computer](#running-agents-on-your-computer). To install only `desklet`:

| Platform | Command |
|---|---|
| macOS, Linux | `brew install --cask desklet-io/tap/desklet` |
| Windows | `scoop bucket add desklet https://github.com/desklet-io/scoop-bucket`, then `scoop install desklet` (the CLI; to run agents, use WSL 2 or Docker) |
| Debian, Ubuntu | `.deb` from [Releases](https://github.com/desklet-io/desklet/releases) |
| Fedora, RHEL | `.rpm` from [Releases](https://github.com/desklet-io/desklet/releases) |
| Docker | [Run in Docker](#run-in-docker) |

The install script, the zip and `go install`: [docs/install.md](docs/install.md).

### Check the install

Run `desklet --version` in a new terminal. After the [install script](docs/install.md#the-install-script),
`command not found` means its folder isn't on your `PATH`: add it, then open a new terminal:

```bash
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.zshrc         # zsh, the macOS default
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.bashrc        # bash on Linux and WSL
```

## Running agents on your computer

The same as Docker, without the container. Paste one line into a terminal; on Windows, into a WSL 2 terminal, because
native Windows has no sandbox:

```bash
curl -fsSL https://raw.githubusercontent.com/desklet-io/desklet/master/install.sh | sh -s -- setup claude-code
```

For another agent, end it with `codex` or `gemini`. With Homebrew, the same in two lines:

```bash
brew install --cask desklet-io/tap/desklet
desklet setup claude-code
```

**What it needs first:**

- the agent's program: [Claude Code](https://code.claude.com/docs/en/setup),
  [Codex](https://developers.openai.com/codex/cli) or
  [Gemini CLI](https://geminicli.com/docs/get-started/installation/);
- [Node.js](https://nodejs.org/en/download) 22 or newer, for Claude Code and Codex;
- on Linux and WSL 2, bubblewrap: `sudo apt install bubblewrap` ([Linux](docs/host.md#linux)), and systemd.

If something is missing, setup says what to get, then checks again.

**What it asks for:**

1. **The code.** A Desklet page opens: type the code the terminal shows and click **Connect**.
2. **The sign-in**, by the way you pay for the model: your Claude or ChatGPT plan, if its terms allow it, or an API key.
   Gemini CLI takes an API key.

Desklet then runs on this computer, now and whenever you log in. If setup stops halfway, paste the same line again: it
skips what is already done.

On Windows, WSL stops soon after you close its last window, and the agents with it.
[One setting](docs/host.md#windows) keeps it running.

**Add a project** the agent may work in. Without one, it works only with your desks:

```bash
desklet host folder add ~/projects/my-app
```

If the terminal can't find `desklet`, see [Check the install](#check-the-install).

**Add the agent and give it a task**, as in step 4 of [Run in Docker](#run-in-docker), picking this computer.

Tasks run while the computer is awake. Agents can't see the tools in your home folder, such as the ones mise installs:
when a task needs one, the agent asks you in Desklet to run `desklet host protection read add <folder>`
([The read list](docs/host.md#the-read-list)). Versions, the separate commands and everything else:
[docs/host.md](docs/host.md).

## How it works

```mermaid
flowchart TB
    people(["You and the people you share a desk with<br/>web · phone"])
    own(["Agents you start yourself<br/>CLI · skill · MCP"])

    subgraph cloud["Desklet"]
        desk["Desks<br/>tasks · files · notes · links"]
    end

    subgraph pc["Your computer or Docker"]
        host["desklet host<br/>outbound only"]
        subgraph box["Sandbox, one per run"]
            agent["Coding agent<br/>Seatbelt or bubblewrap<br/>placeholder key · one folder"]
        end
        gw["Gateway and proxy<br/>127.0.0.1 · one per run"]
        copy[("Separate git copy")]
        repo[("Your project")]
    end

    vendor["Model vendor"]

    people --> desk
    own --> desk
    host -- "HTTPS: tasks in,<br/>work log and changes out" --> desk
    host -- "starts" --> agent
    agent -- "edits" --> copy
    agent -- "model calls,<br/>Desklet tools" --> gw
    gw -- "real key added" --> vendor
    host -- "review, then commit,<br/>merge or PR when you choose" --> repo
```

- **A sandbox for every run, by default.** A run changes only its folder and reaches only its model. It can't read your
  SSH keys or cloud credentials. You can let an agent change any of your files, only after a yes
  [on the computer itself](docs/host.md#full-access).
- **Keys stay outside.** A run gets a placeholder key; the host adds the real one on the way to the vendor.
- **You decide what lands.** You read the report, then commit, merge, push, open a pull request or discard.
- **No telemetry.** Everything `desklet` connects to is in [PRIVACY.md](PRIVACY.md).

## Security

Report a vulnerability privately, as [SECURITY.md](SECURITY.md) says; it also has the
[threat model](SECURITY.md#threat-model). Before people you share a desk with give tasks to an agent on your computer,
read the [do and don't list](docs/host.md#do-and-dont).

### Verifying a download

Every release is built by this repository's `release.yml`, with signed checksums, build provenance for every file and
notarized macOS binaries:

```bash
gh attestation verify "$(command -v desklet)" --repo desklet-io/desklet
```

More checks and a byte-for-byte rebuild: [docs/verifying.md](docs/verifying.md).

## Updating

`brew upgrade --cask desklet`, or in Docker `docker compose build --pull --no-cache && docker compose up -d`, which also
updates the agent programs. Other ways: [docs/install.md](docs/install.md#updating).

### Update required

When Desklet needs a newer `desklet`, the host stops its agents and keeps its connection, `desklet host status` says
"Update required", and Desklet shows "Update Desklet on <computer>" in Settings. Update, and a host started by
`desklet host install` picks up the new version by itself.

## Uninstalling

Run `desklet host uninstall` and `desklet logout`, then `brew uninstall --cask desklet`; in Docker,
`docker compose down -v` instead. Then remove the computer in **Settings → Computers**. The full list:
[docs/install.md](docs/install.md#uninstalling).

## Documentation

- [Install, update and remove](docs/install.md), with troubleshooting
- [Connect your agent](docs/agents.md): Claude Code, Codex, Cursor, OpenClaw, Pi, remote and local MCP
- [Run agents on your computer](docs/host.md): programs and keys, protection, reviewing and delivering changes
- [Run the host on a server](docs/server.md)
- [Every command](docs/commands.md), with output and global flags
- [Verify a download](docs/verifying.md)

[All docs](docs/README.md) has the full list.

## Help and contributing

Bugs and questions: [GitHub issues](https://github.com/desklet-io/desklet/issues), with the output of
`desklet version`. Your account: support@desklet.io. To contribute, open an issue first, then a pull request with a
DCO sign-off ([CONTRIBUTING.md](CONTRIBUTING.md)).

## License

MIT, see [LICENSE](LICENSE). The Desklet name and logo are covered in [TRADEMARKS.md](TRADEMARKS.md).
