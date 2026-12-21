# Go conventions for this repo

- Module path: `github.com/sixlive/tmux-sessions`. Go version: the one in
  `go.mod`. Binary: `cmd/tmux-sessions`. Packages live under `internal/`.
- Must build and pass tests on macOS and Linux (amd64 and arm64) with
  `CGO_ENABLED=0`. No darwin-only or linux-only APIs unless behind build tags
  with an implementation for the other OS; prefer portable approaches (for
  example `ps -A -o pid=,ppid=,args=` over `/proc` or `sysctl`).
- Dependencies: standard library first. The only approved third-party module
  is `github.com/BurntSushi/toml` for the config file. Ask the lead before
  adding anything else.
- Errors: wrap with `fmt.Errorf("...: %w", err)`; no panics outside `main`
  for runtime conditions. Never silently fall back: when restore cannot use a
  saved directory or command, log a warning that names the pane.
- Parsing tmux output: always use a field separator that cannot appear in
  tmux names in practice (`\x1f`), split with `strings.Split` (never
  whitespace-collapsing helpers like `strings.Fields` or shell `read`), and
  reject any record whose field count is wrong. Empty fields are valid values.
  This project exists because tmux-resurrect lost empty fields.
- Files are written atomically: write to a temp file in the same directory,
  fsync, rename.
- `gofmt` clean, `go vet ./...` clean, `go test -race ./...` passing before
  you report done. Keep functions small and named for what they do; comments
  explain why, not what.
