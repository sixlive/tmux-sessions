# Testing

- Every behaviour in docs/spec.md needs a test that fails if the behaviour
  breaks. Don't assert on things the test itself set up; assert on what the
  code under test produced.
- Integration tests drive a real tmux binary on an isolated socket (see
  tmux-safety.md). Put the harness in `internal/testtmux` and reuse it. Skip
  (not fail) with a clear message when `tmux` is not on PATH, except in CI,
  where `CI=true` makes a missing tmux a failure.
- Round-trip tests are the core: build a layout on server A, save, kill A,
  restore onto fresh server B, and compare sessions, windows, panes, cwd,
  titles, layout, active/zoomed/alternate state.
- Required regression test: a pane whose title is the empty string must
  round-trip with its directory intact.
- Process restore is tested with stub executables placed on a temp PATH
  (a fake `claude` that writes its argv to a file, etc.), never the real ones.
- Tests must not sleep for fixed long periods; poll with a short interval and
  a deadline (helper in testtmux).
