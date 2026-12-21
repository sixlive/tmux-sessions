// Package testtmux starts isolated tmux servers for tests.
//
// Every server runs on its own -L socket with -f /dev/null (or a config file
// the test supplies), panes run /bin/sh, TMUX and TMUX_PANE are removed from
// the environment, and the server is killed in t.Cleanup. Nothing here ever
// talks to the developer's own tmux server.
package testtmux

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sixlive/tmux-sessions/internal/tmux"
)

var counter atomic.Int64

// Server is an isolated tmux server owned by one test.
type Server struct {
	t      testing.TB
	socket string       // socket file, removed after the server exits
	Name   string       // the -L socket name
	Client *tmux.Client // targets this server only
	Env    []string     // clean environment used for every process
}

// Option configures Start.
type Option func(*options)

type options struct {
	configFile string
	configText string
	name       string
}

// WithConfigFile starts the server with -f path instead of -f /dev/null.
func WithConfigFile(path string) Option { return func(o *options) { o.configFile = path } }

// WithSocketName starts the server on the given -L socket name instead of
// a generated one, so a test can start a second server on the same socket.
// The name must start with "tmux-sessions-test-".
func WithSocketName(name string) Option { return func(o *options) { o.name = name } }

// WithConfig writes text to a temp tmux.conf and starts the server with it.
func WithConfig(text string) Option { return func(o *options) { o.configText = text } }

// Require skips the test when tmux is not installed, except under CI=true
// where a missing tmux is a failure.
func Require(t testing.TB) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		if os.Getenv("CI") == "true" {
			t.Fatalf("tmux not found on PATH and CI=true: %v", err)
		}
		t.Skip("tmux not found on PATH; skipping integration test")
	}
}

// UniqueName returns a socket name no other test uses, starting with
// "tmux-sessions-test-" and then tag (if any).
func UniqueName(tag string) string {
	if tag != "" {
		tag += "-"
	}
	return fmt.Sprintf("tmux-sessions-test-%s%d-%d-%d", tag, os.Getpid(), counter.Add(1), time.Now().UnixNano()%100000)
}

// Env returns the clean environment tests should use for anything that may
// run tmux: no TMUX/TMUX_PANE, a plain /bin/sh with no startup files.
func Env() []string {
	var env []string
	for _, kv := range tmux.CleanEnv(os.Environ()) {
		switch {
		case strings.HasPrefix(kv, "SHELL="), strings.HasPrefix(kv, "ENV="),
			strings.HasPrefix(kv, "BASH_ENV="), strings.HasPrefix(kv, "PROMPT_COMMAND="):
			continue
		}
		env = append(env, kv)
	}
	return append(env, "SHELL=/bin/sh", "HISTFILE=/dev/null")
}

// Start launches an empty server that stays up with no sessions
// (exit-empty off) and uses /bin/sh for panes.
func Start(t testing.TB, opts ...Option) *Server {
	t.Helper()
	Require(t)
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	cfg := "/dev/null"
	switch {
	case o.configFile != "":
		cfg = o.configFile
	case o.configText != "":
		cfg = filepath.Join(t.TempDir(), "tmux.conf")
		if err := os.WriteFile(cfg, []byte(o.configText), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	name := o.name
	switch {
	case name == "":
		name = UniqueName("")
	case !strings.HasPrefix(name, "tmux-sessions-test-"):
		t.Fatalf("socket name %q must start with tmux-sessions-test-", name)
	}
	env := Env()
	s := &Server{
		t:      t,
		Name:   name,
		Env:    env,
		Client: &tmux.Client{SocketName: name, ConfigFile: cfg, Env: env},
	}
	t.Cleanup(s.Kill)
	s.start()
	return s
}

func (s *Server) start() {
	s.t.Helper()
	if _, err := s.Client.Run(context.Background(), "start-server", ";",
		"set-option", "-s", "exit-empty", "off", ";",
		"set-option", "-g", "default-shell", "/bin/sh"); err != nil {
		s.t.Fatalf("start tmux server %s: %v", s.Name, err)
	}
	if s.socket == "" {
		s.socket = s.Display("#{socket_path}")
	}
}

// Restart kills the server and starts a new, empty one on the same socket.
func (s *Server) Restart() {
	s.t.Helper()
	s.Kill()
	s.start()
}

// Kill stops the server and removes its socket file. Safe to call more
// than once.
func (s *Server) Kill() {
	_, _ = s.Client.Run(context.Background(), "kill-server")
	// The server exits asynchronously; wait so a later test or the restore
	// under test cannot reach a dying server.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := s.Client.Run(context.Background(), "list-sessions"); err != nil && tmux.IsNoServer(err) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	// tmux leaves the socket file behind when killed.
	if s.socket != "" {
		_ = os.Remove(s.socket)
	}
}

// Run runs a tmux command on this server and fails the test on error.
func (s *Server) Run(args ...string) string {
	s.t.Helper()
	out, err := s.Client.Run(context.Background(), args...)
	if err != nil {
		s.t.Fatalf("tmux %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSuffix(out, "\n")
}

// Query runs a listing command on this server and fails the test on error.
func (s *Server) Query(fields []string, args ...string) [][]string {
	s.t.Helper()
	recs, err := s.Client.Query(context.Background(), fields, args...)
	if err != nil {
		s.t.Fatalf("query %s: %v", strings.Join(args, " "), err)
	}
	return recs
}

// Display evaluates a format, failing the test on error.
func (s *Server) Display(format string, args ...string) string {
	s.t.Helper()
	out, err := s.Client.Display(context.Background(), format, args...)
	if err != nil {
		s.t.Fatalf("display %q: %v", format, err)
	}
	return out
}

// NewSession creates a detached session of size w x h starting in dir and
// returns its first pane id.
func (s *Server) NewSession(name, dir string, w, h int) string {
	s.t.Helper()
	return s.Run("new-session", "-d", "-s", name, "-c", dir,
		"-x", fmt.Sprint(w), "-y", fmt.Sprint(h), "-P", "-F", "#{pane_id}")
}

// NewWindow creates a detached window at session:index in dir and returns
// its first pane id. An empty name leaves automatic-rename on.
func (s *Server) NewWindow(session string, index int, dir, name string) string {
	s.t.Helper()
	args := []string{"new-window", "-d", "-t", fmt.Sprintf("=%s:%d", session, index), "-c", dir, "-P", "-F", "#{pane_id}"}
	if name != "" {
		args = append(args, "-n", name)
	}
	return s.Run(args...)
}

// Split splits target (a pane id) and returns the new pane id. horizontal
// puts the new pane to the right instead of below.
func (s *Server) Split(target, dir string, horizontal bool) string {
	s.t.Helper()
	args := []string{"split-window", "-d", "-t", target, "-c", dir, "-P", "-F", "#{pane_id}"}
	if horizontal {
		args = append(args, "-h")
	}
	return s.Run(args...)
}

// AttachControl attaches a control-mode client to session and returns its
// client name. Control clients count as attached clients, need no terminal,
// and detach when the test ends.
func (s *Server) AttachControl(session string) string {
	s.t.Helper()
	before := s.clientNames()
	cmd := exec.Command("tmux", s.Client.Args("-C", "attach-session", "-t", "="+session)...)
	cmd.Env = s.Env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		s.t.Fatal(err)
	}
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		s.t.Fatalf("attach control client: %v", err)
	}
	s.t.Cleanup(func() {
		_ = stdin.Close()
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	})
	var name string
	WaitFor(s.t, 5*time.Second, "control client to attach", func() bool {
		for n := range s.clientNames() {
			if !before[n] {
				name = n
				return true
			}
		}
		return false
	})
	return name
}

func (s *Server) clientNames() map[string]bool {
	out, err := s.Client.Run(context.Background(), "list-clients", "-F", "#{client_name}")
	names := map[string]bool{}
	if err != nil {
		return names
	}
	for _, n := range strings.Split(strings.TrimSpace(out), "\n") {
		if n != "" {
			names[n] = true
		}
	}
	return names
}

// WaitForPaneCwd waits until pane reports dir as its current path.
func (s *Server) WaitForPaneCwd(pane, dir string) {
	s.t.Helper()
	WaitFor(s.t, 5*time.Second, "pane "+pane+" cwd "+dir, func() bool {
		out, err := s.Client.Display(context.Background(), "#{pane_current_path}", "-t", pane)
		return err == nil && out == dir
	})
}

// WaitForShell waits until pane's shell is running and its window has been
// automatically renamed after it. Until then pane_current_command and
// window_name are still changing, so two saves of an "unchanged" server can
// differ. The shell's name varies by OS (/bin/sh is bash on macOS, dash on
// Debian), so it waits for the two to agree and hold steady across two polls
// instead of matching a name.
func (s *Server) WaitForShell(pane string) {
	s.t.Helper()
	var last string
	WaitFor(s.t, 5*time.Second, "pane "+pane+" shell to start", func() bool {
		out, err := s.Client.Display(context.Background(), "#{pane_current_command}\x1f#{window_name}", "-t", pane)
		if err != nil {
			return false
		}
		cmd, name, _ := strings.Cut(out, "\x1f")
		steady := out == last
		last = out
		return steady && cmd != "" && cmd == name
	})
}

// WaitFor polls cond every 20ms until it is true or timeout passes.
func WaitFor(t testing.TB, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", timeout, what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TempDir returns a test temp dir with symlinks resolved, since tmux reports
// resolved paths (macOS /var is a link to /private/var).
func TempDir(t testing.TB) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

var (
	oldLayoutChecksum = regexp.MustCompile(`^[0-9a-f]{4},`)
	oldLayoutPaneID   = regexp.MustCompile(`(\d+x\d+,\d+,\d+),\d+`)
	jsonPaneID        = regexp.MustCompile(`,"I":"%\d+"`)
)

// NormalizeLayout strips the parts of a window_layout that legitimately
// differ between servers, the pane ids (and in the old format the checksum
// that covers them), so two layouts can be compared. Pane indexes ("i")
// and the last-pane marker ("l") are kept: restore must reproduce them.
func NormalizeLayout(layout string) string {
	if strings.HasPrefix(layout, "{") {
		return jsonPaneID.ReplaceAllString(layout, "")
	}
	return oldLayoutPaneID.ReplaceAllString(oldLayoutChecksum.ReplaceAllString(layout, ""), "$1")
}
