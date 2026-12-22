// Package tmux runs tmux commands against one chosen server and parses their
// output without losing empty fields.
package tmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Sep separates fields in query output. tmux names never contain it in
// practice, and unlike tabs or spaces it is never collapsed.
const Sep = "\x1f"

// DefaultTimeout bounds a single tmux invocation so a wedged server cannot
// hang a save forever.
const DefaultTimeout = 10 * time.Second

// Client runs tmux against one server. The zero value targets the default
// server.
type Client struct {
	SocketName string // tmux -L
	SocketPath string // tmux -S
	// ConfigFile is passed as -f. It only matters if a command ends up
	// starting a server; tests set it to /dev/null.
	ConfigFile string
	// Env is the environment for tmux processes. Nil means os.Environ()
	// without TMUX and TMUX_PANE: the socket is always explicit, and an
	// inherited $TMUX must never redirect a command to another server.
	Env     []string
	Binary  string // default "tmux"
	Timeout time.Duration
}

// Resolve picks the server: socketName (-L) or socketPath (-S) when given
// (socketPath wins if both are), else the socket in $TMUX when running
// inside tmux, else the default server.
func Resolve(socketName, socketPath string, getenv func(string) string) *Client {
	switch {
	case socketPath != "":
		return &Client{SocketPath: socketPath}
	case socketName != "":
		return &Client{SocketName: socketName}
	default:
		return &Client{SocketPath: SocketFromTMUX(getenv("TMUX"))}
	}
}

// SocketFromTMUX returns the socket path in a $TMUX value
// ("/path/to/socket,pid,session"), or "" when unset.
func SocketFromTMUX(v string) string {
	if v == "" {
		return ""
	}
	path, _, _ := strings.Cut(v, ",")
	return path
}

// Describe names the target server for humans.
func (c *Client) Describe() string {
	switch {
	case c.SocketPath != "":
		return "socket " + c.SocketPath
	case c.SocketName != "":
		return "socket name " + c.SocketName
	default:
		return "default server"
	}
}

// Args returns the full argv (without the binary) for a tmux command.
//
// -u always: without a UTF-8 locale (LANG=C, or none under launchd, cron or
// env -i) the tmux client replaces control and non-ASCII bytes in its output
// with "_", which would turn the \x1f field separator, and any non-ASCII
// session name or path, into underscores.
func (c *Client) Args(args ...string) []string {
	out := []string{"-u"}
	if c.SocketName != "" {
		out = append(out, "-L", c.SocketName)
	}
	if c.SocketPath != "" {
		out = append(out, "-S", c.SocketPath)
	}
	if c.ConfigFile != "" {
		out = append(out, "-f", c.ConfigFile)
	}
	return append(out, args...)
}

// Run executes one tmux command and returns its stdout. Each call is
// bounded by Timeout (DefaultTimeout when zero) as well as by ctx.
func (c *Client) Run(ctx context.Context, args ...string) (string, error) {
	timeout := c.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	bin := c.Binary
	if bin == "" {
		bin = "tmux"
	}
	cmd := exec.CommandContext(ctx, bin, c.Args(args...)...)
	cmd.Env = c.env()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), &Error{Args: args, Stderr: strings.TrimSpace(stderr.String()), Err: err}
	}
	return stdout.String(), nil
}

func (c *Client) env() []string {
	if c.Env != nil {
		return c.Env
	}
	return CleanEnv(os.Environ())
}

// CleanEnv drops TMUX and TMUX_PANE from env.
func CleanEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// Error is a failed tmux invocation.
type Error struct {
	Args   []string
	Stderr string
	Err    error
}

func (e *Error) Error() string {
	name := "tmux"
	if len(e.Args) > 0 {
		name = "tmux " + e.Args[0]
	}
	if e.Stderr != "" {
		return fmt.Sprintf("%s: %s", name, e.Stderr)
	}
	return fmt.Sprintf("%s: %v", name, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

// IsNoServer reports whether err means no tmux server is listening on the
// target socket.
func IsNoServer(err error) bool {
	var te *Error
	if !errors.As(err, &te) {
		return false
	}
	return strings.Contains(te.Stderr, "no server running") ||
		strings.Contains(te.Stderr, "error connecting to")
}

// Format joins tmux format fields with Sep.
func Format(fields ...string) string {
	return strings.Join(fields, Sep)
}

// Query runs a listing command (e.g. "list-panes", "-a") with -F set to
// fields joined by Sep and returns one record per output line, each with
// exactly len(fields) values. Any malformed record fails the whole query.
func (c *Client) Query(ctx context.Context, fields []string, args ...string) ([][]string, error) {
	out, err := c.Run(ctx, slices.Concat(args, []string{"-F", Format(fields...)})...)
	if err != nil {
		return nil, err
	}
	recs, err := ParseRecords(out, len(fields))
	if err != nil {
		return nil, fmt.Errorf("tmux %s: %w", args[0], err)
	}
	return recs, nil
}

// QueryPartial is Query for callers that can do without some records: it
// returns the well-formed records and, separately, the raw lines that had
// the wrong field count (e.g. pieces of a record split by a newline in a
// directory name).
func (c *Client) QueryPartial(ctx context.Context, fields []string, args ...string) (recs [][]string, malformed []string, err error) {
	out, err := c.Run(ctx, slices.Concat(args, []string{"-F", Format(fields...)})...)
	if err != nil {
		return nil, nil, err
	}
	recs, malformed = SplitRecords(out, len(fields))
	return recs, malformed, nil
}

// Display evaluates a format on the server (display-message -p).
func (c *Client) Display(ctx context.Context, format string, args ...string) (string, error) {
	out, err := c.Run(ctx, slices.Concat([]string{"display-message", "-p"}, args, []string{format})...)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(out, "\n"), nil
}

// DisplayFields evaluates several formats in one call and checks the count.
func (c *Client) DisplayFields(ctx context.Context, fields []string, args ...string) ([]string, error) {
	out, err := c.Run(ctx, slices.Concat([]string{"display-message", "-p"}, args, []string{Format(fields...)})...)
	if err != nil {
		return nil, err
	}
	return oneRecord(out, len(fields), "display-message")
}

// RunRecord runs a command that creates something and prints it with
// -P -F (new-session, new-window, split-window), and returns the printed
// fields.
func (c *Client) RunRecord(ctx context.Context, fields []string, args ...string) ([]string, error) {
	out, err := c.Run(ctx, slices.Concat(args, []string{"-P", "-F", Format(fields...)})...)
	if err != nil {
		return nil, err
	}
	return oneRecord(out, len(fields), args[0])
}

// oneRecord parses output that must hold exactly one record of n fields.
func oneRecord(out string, n int, cmd string) ([]string, error) {
	recs, err := ParseRecords(out, n)
	if err != nil {
		return nil, fmt.Errorf("tmux %s: %w", cmd, err)
	}
	if len(recs) != 1 {
		return nil, fmt.Errorf("tmux %s: got %d records, want 1: %q", cmd, len(recs), out)
	}
	return recs[0], nil
}

// ServerOption reads a server option; "" when unset.
func (c *Client) ServerOption(ctx context.Context, name string) (string, error) {
	out, err := c.Run(ctx, "show-options", "-s", "-q", "-v", name)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(out, "\n"), nil
}

// SetServerOption sets a server option.
func (c *Client) SetServerOption(ctx context.Context, name, value string) error {
	_, err := c.Run(ctx, "set-option", "-s", name, value)
	return err
}

// UnsetServerOption removes a user (@) server option; unset ones are fine.
func (c *Client) UnsetServerOption(ctx context.Context, name string) error {
	_, err := c.Run(ctx, "set-option", "-s", "-q", "-u", name)
	return err
}

// ServerInfo identifies a running tmux server.
type ServerInfo struct {
	PID        int
	StartTime  int64 // unix seconds
	Version    string
	SocketPath string
}

// Server reads the identity of the server c talks to.
func (c *Client) Server(ctx context.Context) (ServerInfo, error) {
	f, err := c.DisplayFields(ctx, []string{"#{pid}", "#{start_time}", "#{version}", "#{socket_path}"})
	if err != nil {
		return ServerInfo{}, err
	}
	pid, err := strconv.Atoi(f[0])
	if err != nil {
		return ServerInfo{}, fmt.Errorf("server pid %q: %w", f[0], err)
	}
	start, err := strconv.ParseInt(f[1], 10, 64)
	if err != nil {
		return ServerInfo{}, fmt.Errorf("server start_time %q: %w", f[1], err)
	}
	return ServerInfo{PID: pid, StartTime: start, Version: f[2], SocketPath: f[3]}, nil
}

// AttachedClient is a client attached to the server.
type AttachedClient struct {
	Name        string
	Session     string
	LastSession string
}

// ActiveClient returns the most recently active attached client, or nil
// when no client is attached to a session.
func (c *Client) ActiveClient(ctx context.Context) (*AttachedClient, error) {
	recs, err := c.Query(ctx, []string{"#{client_activity}", "#{client_name}", "#{client_session}", "#{client_last_session}"}, "list-clients")
	if err != nil {
		return nil, err
	}
	var best *AttachedClient
	var bestActivity int64 = -1
	for _, r := range recs {
		if r[2] == "" {
			continue
		}
		activity, err := strconv.ParseInt(r[0], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("client_activity %q: %w", r[0], err)
		}
		if activity > bestActivity {
			bestActivity = activity
			best = &AttachedClient{Name: r[1], Session: r[2], LastSession: r[3]}
		}
	}
	return best, nil
}

// ErrFieldCount is returned for a record with the wrong number of fields.
var ErrFieldCount = errors.New("wrong field count")

// ParseRecords splits query output into records of exactly n fields.
// Empty fields are kept as "". Empty output means no records. Any record
// with the wrong field count is an error.
func ParseRecords(out string, n int) ([][]string, error) {
	recs, malformed := SplitRecords(out, n)
	if len(malformed) > 0 {
		line := malformed[0]
		return nil, fmt.Errorf("%w: got %d, want %d: %q", ErrFieldCount, strings.Count(line, Sep)+1, n, line)
	}
	return recs, nil
}

// SplitRecords splits query output into the records with exactly n fields
// and the raw lines that have another count. Empty fields are kept as "".
func SplitRecords(out string, n int) (recs [][]string, malformed []string) {
	if out == "" {
		return nil, nil
	}
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		if fields := strings.Split(line, Sep); len(fields) == n {
			recs = append(recs, fields)
		} else {
			malformed = append(malformed, line)
		}
	}
	return recs, malformed
}

// EscapeFormat protects s from format expansion. tmux expands #{...} in
// arguments such as -c, -n, -s and select-pane -T, so a literal '#' must be
// doubled to survive.
func EscapeFormat(s string) string {
	return strings.ReplaceAll(s, "#", "##")
}

// ParseFlag reads a tmux boolean ("1"/"0", "on"/"off").
func ParseFlag(v string) (bool, error) {
	switch v {
	case "1", "on":
		return true, nil
	case "0", "off":
		return false, nil
	}
	return false, fmt.Errorf("not a tmux flag: %q", v)
}
