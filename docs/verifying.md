# Verifying a download

Every release is built by the `release.yml` workflow in this repository. Each check below proves one thing, and you
don't have to trust the download page for any of them:

- **Build provenance** proves a file came from `release.yml` in this repository, at the release tag.
- **The cosign signature** covers `checksums.txt`, so the checksums prove every file you downloaded.
- **Notarization** covers the macOS binaries.
- **A rebuild** proves the Linux and Windows binaries match the source byte for byte.

Put the version you downloaded in place of X.Y.Z.

## Build provenance

With the [GitHub CLI](https://cli.github.com) signed in, check an archive, a package or the installed binary, however
you installed it:

```bash
gh attestation verify desklet_X.Y.Z_linux_amd64.tar.gz --repo desklet-io/desklet \
  --signer-workflow desklet-io/desklet/.github/workflows/release.yml --source-ref refs/tags/vX.Y.Z
gh attestation verify "$(command -v desklet)" --repo desklet-io/desklet \
  --signer-workflow desklet-io/desklet/.github/workflows/release.yml \
  --source-ref "refs/tags/v$(desklet --version | cut -d ' ' -f 2)"
```

On Windows, use PowerShell. Scoop puts a shim on `PATH`, so check the binary in its app folder instead:

```powershell
gh attestation verify (Get-Command desklet).Source --repo desklet-io/desklet `
  --signer-workflow desklet-io/desklet/.github/workflows/release.yml `
  --source-ref "refs/tags/v$((desklet --version).Split(' ')[1])"
gh attestation verify "$env:USERPROFILE\scoop\apps\desklet\current\desklet.exe" --repo desklet-io/desklet `
  --signer-workflow desklet-io/desklet/.github/workflows/release.yml `
  --source-ref "refs/tags/v$((desklet --version).Split(' ')[1])"
```

## Signed checksums

Check the signature with [cosign](https://github.com/sigstore/cosign) v3 or newer (or v2 with `--new-bundle-format`),
then check the files you downloaded against the checksums:

```bash
cosign verify-blob --bundle checksums.txt.sigstore.json \
  --certificate-identity https://github.com/desklet-io/desklet/.github/workflows/release.yml@refs/tags/vX.Y.Z \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com checksums.txt
sha256sum --ignore-missing -c checksums.txt          # macOS: shasum -a 256 --ignore-missing -c checksums.txt
```

## Container image

The image `ghcr.io/desklet-io/desklet` ([server.md](server.md)) is signed with cosign and carries build provenance:

```bash
cosign verify ghcr.io/desklet-io/desklet:X.Y.Z \
  --certificate-identity https://github.com/desklet-io/desklet/.github/workflows/release.yml@refs/tags/vX.Y.Z \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
gh attestation verify oci://ghcr.io/desklet-io/desklet:X.Y.Z --repo desklet-io/desklet \
  --signer-workflow desklet-io/desklet/.github/workflows/release.yml --source-ref refs/tags/vX.Y.Z
```

## macOS signature and notarization

This checks the Developer ID signature and Apple's notarization:

```bash
codesign -vvvv -R="notarized" --check-notarization "$(command -v desklet)"
```

## Rebuilding from source

The Linux and Windows binaries can be rebuilt byte for byte. Take the Go version from `go version -m desklet` on the
downloaded binary and put it in place of the one below. Then build from a fresh git clone of the tag, with no other
`GO*` variables set:

```bash
git clone --depth 1 --branch vX.Y.Z https://github.com/desklet-io/desklet && cd desklet
GOFLAGS= GOTOOLCHAIN=go1.27.5 CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -tags=forceposix -ldflags="-s -w -X main.revision=X.Y.Z" -o ../desklet-rebuilt ./cmd/desklet
```

For another platform, change `GOOS` and `GOARCH`. Then compare `sha256sum ../desklet-rebuilt` with the binary from the
archive.

Build from a clean clone. A stray file in it, or a build from the source tarball, stamps different version control
facts into the binary, and you'll get different bytes. The macOS binaries won't match a rebuild because they carry
Apple's signature, so check them with the provenance and notarization checks above.

For what the release process is built to do, see [Release integrity in SECURITY.md](../SECURITY.md#release-integrity).
