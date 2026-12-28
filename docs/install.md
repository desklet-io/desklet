# Installing desklet

Every way to install, update and remove `desklet`. The quickest ones are in the
[README](../README.md#quick-start). To run agents on this computer, use the script
[with `setup`](#install-and-set-up-in-one-line).

| System | CPUs | Install with |
|---|---|---|
| Docker | arm64, amd64 | the image `ghcr.io/desklet-io/desklet` ([Run in Docker](../README.md#run-in-docker)) |
| macOS | Apple silicon, Intel | Homebrew, the install script |
| Linux and WSL 2 | arm64, amd64 | Homebrew, the install script, `.deb`, `.rpm` |
| Windows | arm64, amd64 | winget, scoop, the zip |

## Homebrew

```bash
brew install --cask desklet-io/tap/desklet
```

The macOS binaries are signed and notarized, so Gatekeeper lets them run. The cask also installs shell completion and
the man page (`man desklet`).

## The install script

```bash
curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/desklet-io/desklet/master/install.sh | sh
```

The script installs the latest release into `/usr/local/bin`, or `~/.local/bin` when that isn't writable. It checks
the download against `checksums.txt`, and also checks the signature when `cosign` is installed (or the build provenance
when a signed-in `gh` is). A failed check installs nothing.

Settings go before `sh`: `DESKLET_VERSION=X.Y.Z` for a specific version, `DESKLET_INSTALL_DIR=<dir>` for another folder
or `DESKLET_RELEASES_URL=<https url>` for a mirror of the Releases page.

```bash
curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/desklet-io/desklet/master/install.sh | DESKLET_VERSION=X.Y.Z sh
```

### Install and set up in one line

```bash
curl -fsSL https://raw.githubusercontent.com/desklet-io/desklet/master/install.sh | sh -s -- setup claude-code
```

With `setup`, the script installs `desklet` and starts [`desklet setup`](host.md#setting-up), which gets this computer
ready to run your agents. The program after it is `claude-code`, `codex` or `gemini`; without one, setup asks.

- When an installed `desklet` already has the `setup` command, the script runs that one and downloads nothing. With
  `DESKLET_VERSION` it always downloads that version.
- Setup asks questions. Without a terminal, as in a script or CI, the script only installs `desklet` and prints the
  command to run in a terminal.

## Linux packages

Packages from [Releases](https://github.com/desklet-io/desklet/releases) install `/usr/bin/desklet`, shell completion
and the man page:

```bash
sudo apt install ./desklet_X.Y.Z_linux_amd64.deb     # Debian, Ubuntu
sudo dnf install ./desklet_X.Y.Z_linux_amd64.rpm     # Fedora, RHEL
```

## Windows

With winget or scoop, or the zip from [Releases](https://github.com/desklet-io/desklet/releases) with `desklet.exe` on
your `PATH`:

```powershell
winget install Desklet.Desklet
scoop bucket add desklet https://github.com/desklet-io/scoop-bucket
scoop install desklet
```

The host has no sandbox on native Windows: run it in WSL 2.

## Go

With Go 1.27.5 or newer:

```bash
go install -tags forceposix github.com/desklet-io/desklet/cmd/desklet@latest
```

It installs into `$(go env GOPATH)/bin`.

## Shell completion

The Homebrew cask and the deb and rpm packages install it. Otherwise add the line for your shell, then open a new
terminal:

```bash
echo 'eval "$(desklet completion bash)"' >> ~/.bashrc                    # bash
echo 'source <(desklet completion zsh)' >> ~/.zshrc                      # zsh, after compinit
desklet completion fish > ~/.config/fish/completions/desklet.fish        # fish
desklet completion powershell >> $PROFILE                                # PowerShell
```

## Updating

| Installed with | Update with |
|---|---|
| Docker | `docker compose build --pull --no-cache && docker compose up -d`, which also updates the agent programs |
| Homebrew | `brew upgrade --cask desklet` |
| `install.sh` | the `curl … \| sh` line without `setup` |
| `.deb` or `.rpm` | `sudo apt install` or `sudo dnf install` with the new release |
| winget | `winget upgrade Desklet.Desklet` |
| scoop | `scoop update desklet` |
| `go install` | the same `go install …@latest` line |

If this computer runs your agents, run `desklet setup` after the update: the host keeps running the old version until it
restarts. Docker needs no setup: the update line starts a new container.

## Uninstalling

```bash
desklet host uninstall          # stops the host starting at login
desklet logout                  # logs out and revokes this login
brew uninstall --cask desklet   # or the way you installed it
rm -rf ~/.config/desklet ~/.desklet/host
```

In Docker: `docker compose down -v`. On Windows the folders are `%USERPROFILE%\.config\desklet` and
`%LocalAppData%\Desklet\host`. `desklet logout` doesn't touch the host's connection, so also remove the computer in
**Settings → Computers**. The empty `~/Desklet` folder and each project's `.desklet/` folder, with the agents' separate
copies, stay until you delete them. Every file `desklet` keeps is listed in [PRIVACY.md](../PRIVACY.md).

## Troubleshooting

- **Setup stopped halfway.** Paste the same line again, or run `desklet setup`. It checks each step and skips what is
  already done.
- **Setup can't find a program you installed.** Its installer may have added it only to new terminal windows. Open a
  new one and paste the same line again.
- **Setup asks for Node.js.** Claude Code and Codex need version 22 or newer with npm, from
  [nodejs.org](https://nodejs.org/en/download). Check `node --version` in a new terminal window, then paste the same
  line again.
- **Setup says this `desklet` is too old.** The line with `setup` doesn't update it. Run the same line without
  `-s -- setup …`, or [update](#updating) it the way you installed it, then set up again.
- **`desklet: command not found` after the script.** See [Check the install](../README.md#check-the-install).
- **An agent in a sandbox gets network or permission errors.** See [Agents in a sandbox](agents.md#agents-in-a-sandbox).
- **An app can't find `desklet`.** Apps opened from the Dock or Finder don't see your shell's `PATH`. Use the full path
  from `command -v desklet` ([Local MCP (stdio)](agents.md#local-mcp-stdio)).
- **`desklet mcp` hangs.** Your MCP client starts it for you. Run it in a terminal yourself and it will sit there
  waiting for input.
- **bubblewrap fails on Ubuntu 24.04 or newer.** Ubuntu blocks the user namespaces it needs. `desklet host doctor`
  prints the fix ([Linux](host.md#linux)).
- **You want to see what's going on.** `desklet --debug` logs each request to stderr.
