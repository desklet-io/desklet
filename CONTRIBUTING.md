# Contributing

Thank you for helping. Issues are welcome: bugs, questions and ideas. For a pull request, open an issue first and agree
on the change there, so your work does not go to waste.

## What to expect

- Small fixes and new runtime entries (`internal/runtimes`) are the contributions we expect most.
- A change to the sandbox (`internal/sandbox`) needs an escape test that fails before the change and passes after it.
- The Desklet service enforces every rule. A change must not move a server rule into the client.
- Security issues go through [SECURITY.md](SECURITY.md), not an issue or a pull request.

## Building and testing

Read [docs/architecture.md](docs/architecture.md) first: the packages, how a run flows through them, the build tags and
the tests.

Prerequisites:

- Go, the version in `go.mod`;
- shellcheck, for `make shellcheck`;
- npm, for `make adapters-lock`;
- Docker, for `make release-snapshot` and `make release-test`;
- golangci-lint and goreleaser need no install: the Makefile runs the pinned versions with `go run`;
- on Linux, bubblewrap for the sandbox tests. They skip without it; set `DESKLET_REQUIRE_SANDBOX=1` to make them fail
  instead.

Every make target that builds Go code sets `-tags forceposix` (lint through `.golangci.yml`). A plain `go build` or
`go test` needs it too, and `-tags forceposix,fakeacp` for the end-to-end tests in `cmd/desklet`.

After changing an interface that has a `//go:generate` moq line, run `make generate`.

Keep the drift rules; the tests named in the architecture doc enforce them:

- a new command or flag updates `skills/desklet/SKILL.md` and [docs/commands.md](docs/commands.md), a new host
  command or flag [docs/host.md](docs/host.md);
- a new network destination updates [PRIVACY.md](PRIVACY.md);
- a new or changed Host API route, command or gateway rule updates [docs/protocol.md](docs/protocol.md).

Before a pull request, in this order:

```bash
make fmt               # gofmt and goimports through golangci-lint
make lint              # golangci-lint
make lint-all          # golangci-lint for linux, darwin and windows, as CI does
make vet               # go vet for linux and windows
make test              # tests with -race (CI runs -race on ubuntu-latest only)
make shellcheck        # install.sh
make actionlint        # the GitHub workflows
make vulncheck         # govulncheck for linux, darwin and windows
```

When needed:

```bash
make build             # .bin/desklet
make generate          # regenerate the moq mocks
make adapters-lock     # regenerate the ACP adapter lockfiles
make release-check     # goreleaser check
make release-snapshot  # a local release build into dist/, nothing published
make release-test      # the snapshot, then install.sh, the rebuild check, the packages and the image's protection
```

`vendor/` is exactly the output of `go mod vendor`; never edit it by hand.

## Updating an ACP adapter

Change `Version` in the runtime's file in `internal/runtimes` (`claude.go`, `codex.go`) and the same version
in `internal/runtimes/adapters/<bin>/package.json`, run `make adapters-lock`, read the lockfile diff (new packages,
any `resolved` host other than `registry.npmjs.org`), then `make test`. The test `TestAdapter_lock` fails when the two
versions or the lockfile disagree.

## Trying an adapter from PATH

The host runs only the pinned adapter. To try a local build, start the host service with `DESKLET_ADAPTER_PATH=1`:
the host then takes the adapter from `PATH` when it is at least the pinned version. A `PATH` folder inside a folder
you added or inside the host directory is still skipped. Only the host's own environment counts; a task cannot set it.

## Sign-off

Every commit carries a sign-off under the [Developer Certificate of Origin 1.1](https://developercertificate.org):

```bash
git commit -s
```

It adds `Signed-off-by: Your Name <you@example.com>` to the message, and says you have the right to submit the change.
The DCO check on pull requests requires it.

## License

By contributing, you agree that your contributions are licensed under the [MIT license](LICENSE).
