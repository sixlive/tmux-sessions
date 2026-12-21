#!/bin/sh
# Install tmux-sessions from GitHub Releases.
#
#   curl -fsSL https://raw.githubusercontent.com/sixlive/tmux-sessions/main/install.sh | bash
#
# Environment:
#   VERSION      release tag to install, e.g. v0.1.0 (default: latest)
#   INSTALL_DIR  where to put the binary (default: ~/.local/bin)
#
# Everything runs inside main, called on the last line, so a download that is
# cut off partway never executes half a script.

set -eu

REPO="sixlive/tmux-sessions"
BIN="tmux-sessions"

say() { printf '%s\n' "$*"; }
die() { printf 'install.sh: %s\n' "$*" >&2; exit 1; }

detect_platform() {
	case "$(uname -s)" in
		Darwin) os=darwin ;;
		Linux) os=linux ;;
		*) die "unsupported OS: $(uname -s) (macOS and Linux only)" ;;
	esac
	case "$(uname -m)" in
		x86_64 | amd64) arch=amd64 ;;
		arm64 | aarch64) arch=arm64 ;;
		*) die "unsupported architecture: $(uname -m) (amd64 and arm64 only)" ;;
	esac
}

# fetch URL FILE. Timeouts matter: the TPM plugin runs this while tmux is
# starting, so a stalled connection must fail instead of hanging tmux.
fetch() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --connect-timeout 10 --max-time 120 "$1" -o "$2"
	elif command -v wget >/dev/null 2>&1; then
		wget -q --timeout=10 --tries=2 "$1" -O "$2"
	else
		die "curl or wget is required"
	fi
}

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d' ' -f1
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | cut -d' ' -f1
	else
		die "sha256sum or shasum is required to verify the download"
	fi
}

main() {
	detect_platform

	version="${VERSION:-latest}"
	install_dir="${INSTALL_DIR:-$HOME/.local/bin}"
	asset="${BIN}_${os}_${arch}.tar.gz"
	# TMUX_SESSIONS_DOWNLOAD_BASE points at a directory holding the release
	# assets; it exists for testing the script against a local build.
	if [ -n "${TMUX_SESSIONS_DOWNLOAD_BASE:-}" ]; then
		base="$TMUX_SESSIONS_DOWNLOAD_BASE"
	elif [ "$version" = "latest" ]; then
		base="https://github.com/$REPO/releases/latest/download"
	else
		base="https://github.com/$REPO/releases/download/$version"
	fi

	tmp="$(mktemp -d)"
	trap 'rm -rf "$tmp"' EXIT INT TERM

	say "Downloading $asset ($version)..."
	fetch "$base/$asset" "$tmp/$asset" || die "download failed: $base/$asset"
	fetch "$base/checksums.txt" "$tmp/checksums.txt" || die "download failed: $base/checksums.txt"

	want="$(awk -v a="$asset" '$2 == a { print $1 }' "$tmp/checksums.txt")"
	[ -n "$want" ] || die "no checksum for $asset in checksums.txt"
	got="$(sha256 "$tmp/$asset")"
	[ "$want" = "$got" ] || die "checksum mismatch for $asset (want $want, got $got)"

	tar -xzf "$tmp/$asset" -C "$tmp"
	mkdir -p "$install_dir"
	# Copy then rename so a running daemon's binary is replaced atomically.
	cp "$tmp/${BIN}_${os}_${arch}/$BIN" "$install_dir/.$BIN.new"
	chmod 0755 "$install_dir/.$BIN.new"
	mv -f "$install_dir/.$BIN.new" "$install_dir/$BIN"

	say "Installed $("$install_dir/$BIN" version) to $install_dir/$BIN"
	case ":$PATH:" in
		*":$install_dir:"*) ;;
		*) say "Note: $install_dir is not on your PATH. Add it, or use the full path in tmux.conf." ;;
	esac
}

main "$@"
