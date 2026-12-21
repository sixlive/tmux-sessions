#!/bin/sh
# TPM entry point: set -g @plugin 'sixlive/tmux-sessions'
#
# Picks a tmux-sessions binary, runs `boot`, and binds prefix C-s / C-r.
# A tmux-sessions on PATH always wins. Otherwise the plugin manages its own
# copy in <plugin dir>/bin, downloaded with install.sh and refreshed when TPM
# moves the checkout to a different commit. It never exits non-zero, so a
# failure cannot break tmux startup.

dir=$(cd "$(dirname "$0")" && pwd) || exit 0
bin_dir="$dir/bin"
managed="$bin_dir/tmux-sessions"
source_file="$bin_dir/.source"

# Escape for tmux format expansion and display.
tmux_escape() { printf '%s' "$1" | sed 's/#/##/g'; }

warn() { tmux display-message "$(tmux_escape "tmux-sessions: $1")" 2>/dev/null || :; }

# Single-quote a value for sh.
shquote() { printf "'%s'" "$(printf '%s' "$1" | sed "s/'/'\\\\''/g")"; }

# head is empty when the plugin dir is not a git checkout.
head=$(git -C "$dir" rev-parse HEAD 2>/dev/null) || head=""

needs_download() {
	[ -x "$managed" ] || return 0
	[ -n "$head" ] || return 1
	[ "$(cat "$source_file" 2>/dev/null)" = "$head" ] || return 0
	return 1
}

download() {
	version=$(git -C "$dir" describe --tags --exact-match 2>/dev/null) || version=latest
	if out=$(INSTALL_DIR="$bin_dir" VERSION="$version" sh "$dir/install.sh" 2>&1); then
		[ -z "$head" ] || printf '%s\n' "$head" >"$source_file"
		return 0
	fi
	warn "download failed: $(printf '%s' "$out" | tail -n 1)"
	return 1
}

if command -v tmux-sessions >/dev/null 2>&1; then
	bin=$(command -v tmux-sessions)
else
	if needs_download; then
		download || :
	fi
	[ -x "$managed" ] || exit 0
	bin="$managed"
fi

"$bin" boot || warn "boot failed"

q=$(shquote "$bin")
q=$(tmux_escape "$q")
tmux bind-key C-s run-shell "$q save --notify"
tmux bind-key C-r run-shell "$q restore --notify"
exit 0
