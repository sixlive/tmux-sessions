# Never touch the user's live tmux server

The person developing this project runs their real work inside tmux on this
machine. Damaging or polluting that server loses their sessions.

- Every tmux command run while developing, testing or debugging must target an
  isolated server: `tmux -L tmux-sessions-test-<something-unique> -f /dev/null ...`
  (or `-S <path in a temp dir>`). Never run bare `tmux ...` against the default
  socket, never `tmux kill-server` without `-L`/`-S`, never `send-keys` to a
  server you did not start.
- Tests must clear `TMUX` and `TMUX_PANE` from the environment of every process
  they start, so nothing inherits the developer's session, and must kill every
  server they start (use `t.Cleanup`).
- Never read from or write to the real save directory
  (`~/.local/share/tmux-sessions`), the real config
  (`~/.config/tmux-sessions/`), `~/.tmux-resurrect`, or the real
  `~/.claude/sessions`. Tests pass temp directories through config/flags/env.
- Reading the live server read-only (`tmux list-sessions`, `display -p`) is
  allowed only when a human asks for it. Agents do not.
