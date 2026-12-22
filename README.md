# tmux-sessions

tmux-sessions saves your tmux sessions and brings them back after tmux restarts. It's a single Go binary that replaces [tmux-resurrect](https://github.com/tmux-plugins/tmux-resurrect) and [tmux-continuum](https://github.com/tmux-plugins/tmux-continuum), and it runs on macOS and Linux.

## Why I built this

I've been running resurrect and continuum for years. I ran into some issues, and neither project has been updated in years.

So I wrote my own. 

## Install

The quickest way is the install script:

```sh
curl -fsSL https://raw.githubusercontent.com/sixlive/tmux-sessions/main/install.sh | bash
```

It figures out your OS and CPU, downloads the matching binary from the latest [release](https://github.com/sixlive/tmux-sessions/releases), checks it against the release's SHA-256 checksums and puts it in `~/.local/bin`. No sudo. Set `INSTALL_DIR` to put it somewhere else, or `VERSION` to pin a release:

```sh
curl -fsSL https://raw.githubusercontent.com/sixlive/tmux-sessions/main/install.sh | VERSION=v0.1.0 INSTALL_DIR=/usr/local/bin bash
```

Piping a script into your shell means trusting it. It's short, so [read it first](install.sh) if you want to.

With Go:

```sh
go install github.com/sixlive/tmux-sessions/cmd/tmux-sessions@latest
```

That puts the binary in `$GOBIN` (`~/go/bin` by default), which needs to be on your `PATH`.

Or download it yourself. Each release has a `.tar.gz` for `darwin_arm64`, `darwin_amd64`, `linux_amd64` and `linux_arm64`, plus `checksums.txt`:

```sh
curl -fsSL https://github.com/sixlive/tmux-sessions/releases/latest/download/tmux-sessions_darwin_arm64.tar.gz | tar -xz
mv tmux-sessions_darwin_arm64/tmux-sessions ~/.local/bin/
```

The binaries aren't signed. If you download one through a browser on macOS, it'll refuse to open until you run `xattr -d com.apple.quarantine` on it. `curl` doesn't have that problem.

Then swap the resurrect and continuum lines in your `tmux.conf` for these:

```tmux
run-shell 'tmux-sessions boot'
bind C-s run-shell 'tmux-sessions save --notify'
bind C-r run-shell 'tmux-sessions restore --notify'
```

Those are the same `prefix` + `C-s` and `prefix` + `C-r` bindings resurrect used, so your fingers don't have to relearn anything.

Keep `boot` in the foreground, without `-b`.

If tmux was started with `tmux start-server`, the server has no sessions yet, and with `-b` it exits before `boot` ever runs.

`run-shell` uses the `PATH` the tmux server started with. If tmux says it can't find `tmux-sessions`, use the full path to the binary in those three lines.

### With TPM

If you use [TPM](https://github.com/tmux-plugins/tpm), add the plugin next to your others and skip everything above:

```tmux
set -g @plugin 'sixlive/tmux-sessions'
```

Hit `prefix` + `I` to install it. The plugin runs `boot` and sets up `prefix` + `C-s` and `prefix` + `C-r` for you.

If `tmux-sessions` is already on your `PATH`, the plugin uses that one. If it isn't, the plugin downloads the release binary into its own folder the first time it loads, and again after `prefix` + `U` pulls a new version. Pin a release with `set -g @plugin 'sixlive/tmux-sessions#v0.1.0'`.

Settings still live in the config file below, and none of them are tmux options.

Keep TPM's `run '~/.tmux/plugins/tpm/tpm'` line in the foreground (no `-b`) for the same reason as above.

### Seeing your saves

Hit `prefix` + `C-s` and you get one line in your status bar, like `✓ Saved 3 sessions, 12 panes`. `prefix` + `C-r` does the same for restores. If something goes wrong, the message tells you why.

The daemon stays quiet by default. If you want to know when it saves, add its indicator to your `tmux.conf`:

```tmux
set -g status-right-length 60
set -ag status-right ' #{@tmux-sessions-status}'
```

You'll see `✓ saved` for 3 seconds whenever an auto-save writes a new snapshot. The rest of the time it's empty.

`✗ save failed` sticks around until a save works. Check `daemon.log` in the save directory for the reason.

tmux cuts `status-right` off at 40 characters by default, and the stock one is already about that long, so that's what the first line is for. Skip it if yours is already higher. If a theme sets your `status-right`, put these after the theme loads. With TPM, that means below the `run '~/.tmux/plugins/tpm/tpm'` line.

## How it works

`boot` runs every time tmux loads your config. When the server has just started, it restores your sessions. Then it starts a small daemon that saves every 15 minutes and quits when the tmux server does. Re-sourcing your config won't restore a second time.

A save captures every session, window and pane: layouts, the directory each pane is in, pane titles, which window and pane are active, zoomed windows and the last window. Snapshots live in `~/.local/share/tmux-sessions`, one JSON file per save, plus a copy of the newest as `last.json`. A save that matches the previous one doesn't write a file.

If you'd rather restore by hand, set `auto_restore = false` and use `prefix` + `C-r`. `restore` is careful about which snapshot it picks for that.

After a reboot the daemon keeps saving your fresh, mostly empty server. When you hit `prefix` + `C-r`, you want what you had *before* the restart. So `restore` takes the newest snapshot from an earlier tmux server and skips the current server's own saves. `restore --latest` takes the newest one no matter what.

It only ever looks at snapshots from the same tmux socket, too. If you start a second server with `tmux -L scratch`, it won't restore your main sessions into it, and its saves won't show up when your main server restores.

It also refuses to write a bad save.

A snapshot with no sessions gets thrown away, and so does one where the tmux server restarted partway through the save. The daemon also doesn't save on its way out when you log out or shut down, since programs are closing by then and that snapshot would be the one you restore next.

When a pane's directory has been deleted, the pane opens in its session's directory (or `$HOME` if that's gone too) and you get a warning naming the pane. Sessions that already exist are left alone.

## Restoring programs

By default you get shells in the right directories. You can switch on three more things in the config.

With `[claude]` enabled, tmux-sessions finds the Claude Code session running in each pane and restores the pane with `claude --resume <id>`, so you're back in the same conversation. This is the one I wanted most, since most of my panes are Claude these days.

With `[nvim]` enabled, Neovim panes come back the way resurrect's `session` strategy did it. If the pane's directory has a `Session.vim` you get `nvim -S`, otherwise the original command runs again.

With `[commands]` enabled, whatever's running in the foreground of a pane runs again if it matches your allowlist. Write entries the way you'd type the command: an exact command line like `composer dev`, or a prefix ending in `*` like `ssh *`. Paths and interpreters get stripped before matching, so `/usr/bin/ssh host` matches `ssh *` and `php /opt/homebrew/bin/composer dev` matches `composer dev`.

Restored programs get typed into the pane's shell, so when one exits you're back at a prompt.

## Config

The config lives at `~/.config/tmux-sessions/config.toml`. Every key is optional, and these are the defaults:

```toml
dir = "~/.local/share/tmux-sessions"
auto_save = true
auto_restore = true
save_interval = "15m"
boot_window = "10s"
keep_days = 30
keep_min = 10

[claude]
enabled = false
sessions_dir = "~/.claude/sessions"
extra_args = []

[nvim]
enabled = false
strategy = "session"   # or "args"

[commands]
enabled = false
allow = []             # e.g. ["composer dev", "ssh *"]
```

`keep_days` and `keep_min` work together: snapshots older than 30 days get deleted, but the newest 10 always stay. `boot_window` is how recently the server has to have started for `boot` to count it as a fresh start.

An unknown key is an error that names the key, so a typo shows up the first time tmux loads, before you've spent ten minutes wondering why a setting does nothing.

## Commands

| Command | What it does |
| --- | --- |
| `tmux-sessions save` | Save now |
| `tmux-sessions restore [FILE] [--latest]` | Restore the previous server's sessions, a specific snapshot, or the newest one |
| `tmux-sessions list` | Saved snapshots, newest first, marking the one `restore` would pick |
| `tmux-sessions status` | Server, daemon and config details |
| `tmux-sessions boot` | Run from `tmux.conf` |
| `tmux-sessions daemon` | The auto-save loop `boot` starts for you |
| `tmux-sessions version` | Print the version |

Every command takes `--socket-name` and `--socket-path` to point at a different tmux server (the same as tmux's `-L` and `-S`), and `--config` for a different config file.

`save` and `restore` also take `--notify`, which is what the key bindings use. It puts the result in the tmux status line and prints nothing to stdout. If it fails while you're attached to tmux, you get the error there and the command still exits 0, so leave `--notify` off in scripts.

## Moving off resurrect

There's no importer.

tmux-sessions starts fresh: get your sessions set up the way you want them, then hit `prefix` + `C-s` or wait for the first auto-save. Your old resurrect saves stay in `~/.tmux-resurrect` until you delete them.

It doesn't save scrollback, and it doesn't support grouped sessions. I don't use either one, so I haven't missed them.

## Development

```sh
go test -race ./...
```

The integration tests need `tmux` on your `PATH`. Every test runs its own tmux server on a separate socket, so your running tmux never gets touched. CI runs the suite on Ubuntu and macOS.

Big thanks to [Bruno Sutic](https://github.com/bruno-) for resurrect and continuum. This project borrows a lot of their thinking, and their key bindings.

## License

MIT. See [LICENSE](LICENSE).
