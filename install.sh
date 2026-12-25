#!/bin/sh
set -eu

REPO=desklet-io/desklet

die() {
	echo "desklet install: $*" >&2
	exit 1
}

need() {
	command -v "$1" >/dev/null 2>&1 || die "$1 is required"
}

detect_os() {
	case "$(uname -s)" in
		Darwin) echo darwin ;;
		Linux) echo linux ;;
		MINGW* | MSYS* | CYGWIN* | Windows_NT) die "on Windows, run 'winget install Desklet.Desklet' or 'scoop install desklet' (see https://github.com/$REPO#installation)" ;;
		*) die "unsupported OS $(uname -s); see https://github.com/$REPO/releases" ;;
	esac
}

detect_arch() {
	case "$(uname -m)" in
		x86_64 | amd64) echo amd64 ;;
		arm64 | aarch64) echo arm64 ;;
		*) die "unsupported CPU $(uname -m); see https://github.com/$REPO/releases" ;;
	esac
}

proto_for() {
	case "$1" in
		https://*) echo '=https' ;;
		http://127.0.0.1[:/]* | http://localhost[:/]* | http://\[::1\][:/]*) echo '=http,https' ;;
		*) die "DESKLET_RELEASES_URL must start with https://" ;;
	esac
}

fetch() {
	curl --proto "$proto" --proto-redir "$proto" --tlsv1.2 --connect-timeout 30 --max-time 600 -fsSL "$@" </dev/null
}

latest_version() {
	url=$(fetch -I -o /dev/null -w '%{url_effective}' "$1/latest") || die "cannot reach $1/latest"
	case "$url" in
		*/tag/v[0-9]*) echo "${url##*/tag/v}" ;;
		*) die "no desklet release found at $1" ;;
	esac
}

check_version() {
	case "$1" in
		'' | *[!A-Za-z0-9.+-]* | [!0-9]*) die "invalid version '$1'" ;;
	esac
}

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d ' ' -f 1
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | cut -d ' ' -f 1
	else
		die "sha256sum or shasum is required"
	fi
}

cosign_flags() {
	command -v cosign >/dev/null 2>&1 || return 1

	ver=$(cosign version 2>/dev/null </dev/null | awk '$1 == "GitVersion:" { print $2 }')
	case "$ver" in
		v[3-9]* | v[1-9][0-9]*) echo "" ;;
		*) cosign verify-blob --help 2>&1 </dev/null | grep -q -- '--new-bundle-format' && echo --new-bundle-format ;;
	esac
}

gh_ready() {
	command -v gh >/dev/null 2>&1 &&
		gh auth status >/dev/null 2>&1 </dev/null &&
		gh attestation verify --help 2>&1 </dev/null | grep -q -- '--source-ref'
}

verify_release() {
	identity="https://github.com/$REPO/.github/workflows/release.yml@refs/tags/v$version"

	if flags=$(cosign_flags); then
		bundle="$tmp/checksums.txt.sigstore.json"
		fetch -o "$bundle" "$base/download/v$version/checksums.txt.sigstore.json" ||
			die "cannot download the signature of checksums.txt for v$version"
		out=$(cosign verify-blob ${flags:+"$flags"} --bundle "$bundle" --certificate-identity "$identity" \
			--certificate-oidc-issuer https://token.actions.githubusercontent.com "$tmp/checksums.txt" 2>&1 </dev/null) ||
			die "the signature of checksums.txt for v$version does not verify: $out"
		echo "Checked the signature of checksums.txt with cosign"
		return
	fi

	if gh_ready; then
		out=$(gh attestation verify "$tmp/$archive" --repo "$REPO" --signer-workflow "$REPO/.github/workflows/release.yml" \
			--source-ref "refs/tags/v$version" 2>&1 </dev/null) ||
			die "the build provenance of $archive does not verify: $out"
		echo "Checked the build provenance with gh"
		return
	fi

	if [ -n "$setup" ]; then
		echo "desklet install: only the checksum was checked (https://github.com/$REPO#verifying-a-download)" >&2
		return
	fi
	echo "desklet install: only the checksum was checked; install cosign or sign in to gh to also check the signature (https://github.com/$REPO#verifying-a-download)" >&2
}

home_relative() {
	case "$1" in
		"$HOME"/*) echo "\$HOME/${1#"$HOME"/}" ;;
		*) echo "$1" ;;
	esac
}

path_command() {
	dir=$(home_relative "$1")
	line="export PATH=\"$dir:\$PATH\""

	shell=${SHELL:-}
	case "${shell##*/}" in
		fish) echo "fish_add_path \"$dir\"" ;;
		zsh) echo "echo '$line' >> ~/.zshrc && source ~/.zshrc" ;;
		bash)
			if [ "$2" = darwin ]; then
				echo "echo '$line' >> ~/.bash_profile && source ~/.bash_profile"
			else
				echo "echo '$line' >> ~/.bashrc && source ~/.bashrc"
			fi
			;;
		*) echo "echo '$line' >> ~/.profile && . ~/.profile" ;;
	esac
}

path_notice() {
	warn='' bold='' off=''
	if [ -t 1 ] && [ -z "${NO_COLOR:-}" ]; then
		warn=$(printf '\033[1;33m') bold=$(printf '\033[1m') off=$(printf '\033[0m')
	fi

	echo
	if [ -n "$setup" ]; then
		echo "To type desklet commands in this terminal later, run this once:"
	else
		echo "${warn}==> Action needed: your terminal can't find desklet yet${off}"
		echo "    $1 is not on your PATH. Run this once to add it:"
	fi
	echo
	echo "    ${bold}$(path_command "$1" "$2")${off}"
}

default_dir() {
	if [ -d /usr/local/bin ] && [ -w /usr/local/bin ]; then
		echo /usr/local/bin
	else
		echo "$HOME/.local/bin"
	fi
}

on_path() {
	case ":$PATH:" in
		*":$1:"*) ;;
		*) return 1 ;;
	esac
}

parse_args() {
	setup='' program='' full=''
	[ $# -gt 0 ] || return 0

	[ "$1" = setup ] || die "unknown argument '$1'; the only one is setup, with a program after it"
	setup=1
	shift

	for arg in "$@"; do
		case "$arg" in
			--full-access) full=1 ;;
			claude-code | codex | gemini)
				[ -z "$program" ] || die "setup takes one program"
				program=$arg
				;;
			*) die "unknown program '$arg'; use claude-code, codex or gemini" ;;
		esac
	done
}

knows_setup() {
	[ -x "$1" ] && usage=$("$1" help setup 2>/dev/null </dev/null) || return 1

	case "$usage" in
		*--full-access*) ;;
		*) [ -z "$full" ] ;;
	esac
}

installed_with_setup() {
	for found in "$(command -v desklet)" "$dir/desklet"; do
		if knows_setup "$found"; then
			echo "$found"
			return
		fi
	done
	return 1
}

# opened, not tested with -r: /dev/tty looks readable even when there is no terminal behind it
has_terminal() {
	[ -t 2 ] && (: </dev/tty) 2>/dev/null
}

run_setup() {
	if ! has_terminal; then
		echo
		echo "Setup asks questions, so it needs a terminal. Run this in one:"
		echo
		echo "    \"$(home_relative "$1")\" setup${program:+ $program}${full:+ --full-access}"
		return
	fi

	# <&2, not </dev/tty: Bun programs such as claude get no keys from /dev/tty on macOS
	status=0
	"$1" setup ${program:+"$program"} ${full:+--full-access} <&2 || status=$?

	on_path "${1%/*}" || path_notice "${1%/*}" "$os"
	return "$status"
}

install_release() {
	need curl
	need tar

	base=${DESKLET_RELEASES_URL:-https://github.com/$REPO/releases}
	proto=$(proto_for "$base")
	arch=$(detect_arch)

	version=${DESKLET_VERSION:-}
	if [ -z "$version" ]; then
		version=$(latest_version "$base")
	fi
	version=${version#v}
	check_version "$version"

	archive="desklet_${version}_${os}_${arch}.tar.gz"
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT

	echo "Downloading desklet v$version for $os/$arch"
	fetch -o "$tmp/$archive" "$base/download/v$version/$archive" ||
		die "desklet v$version for $os/$arch not found at $base/download/v$version/$archive"
	fetch -o "$tmp/checksums.txt" "$base/download/v$version/checksums.txt" ||
		die "cannot download checksums.txt for v$version"
	verify_release

	want=$(awk -v f="$archive" '$2 == f { print $1 }' "$tmp/checksums.txt")
	[ -n "$want" ] || die "checksums.txt has no entry for $archive"
	got=$(sha256 "$tmp/$archive")
	[ "$got" = "$want" ] || die "checksum mismatch for $archive"

	tar -xzf "$tmp/$archive" -C "$tmp" desklet || die "cannot extract desklet from $archive"

	mkdir -p "$dir" || die "cannot create $dir"
	install -m 0755 "$tmp/desklet" "$dir/desklet" || die "cannot install into $dir"
	echo "Installed desklet v$version to $dir/desklet"

	rm -rf "$tmp"
}

main() {
	parse_args "$@"
	os=$(detect_os)
	dir=${DESKLET_INSTALL_DIR:-$(default_dir)}

	if [ -n "$setup" ] && [ -z "${DESKLET_VERSION:-}" ] && bin=$(installed_with_setup); then
		run_setup "$bin"
		return
	fi

	install_release
	if [ -n "$setup" ]; then
		run_setup "$dir/desklet"
		return
	fi

	on_path "$dir" || path_notice "$dir" "$os"

	echo
	echo "Next steps:"
	printf '  %-34s %s\n' "desklet host connect" "let Desklet run agents on this computer" \
		"desklet login" "or use desklet from an agent you run yourself" \
		"npx skills add $REPO" "and teach that agent the desklet commands"
}

main "$@"
