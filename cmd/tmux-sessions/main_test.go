package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sixlive/tmux-sessions/internal/daemon"
	"github.com/sixlive/tmux-sessions/internal/snapshot"
	"github.com/sixlive/tmux-sessions/internal/testtmux"
)

type cli struct {
	t    *testing.T
	vars map[string]string
	dir  string // snapshot dir
}

// newCLI isolates the command from the real home, config and save dir.
func newCLI(t *testing.T) *cli {
	t.Helper()
	root := t.TempDir()
	vars := map[string]string{
		"HOME":            filepath.Join(root, "home"),
		"XDG_CONFIG_HOME": filepath.Join(root, "config"),
		"XDG_DATA_HOME":   filepath.Join(root, "data"),
	}
	return &cli{t: t, vars: vars, dir: filepath.Join(root, "data", "tmux-sessions")}
}

func (c *cli) run(args ...string) (code int, stdout, stderr string) {
	var out, errb bytes.Buffer
	code = run(c.t.Context(), args, &out, &errb, func(k string) string { return c.vars[k] })
	return code, out.String(), errb.String()
}

func (c *cli) mustRun(args ...string) string {
	c.t.Helper()
	code, out, errOut := c.run(args...)
	if code != 0 {
		c.t.Fatalf("%v: exit %d\nstdout: %s\nstderr: %s", args, code, out, errOut)
	}
	return out
}

func TestUsageErrors(t *testing.T) {
	c := newCLI(t)
	for _, args := range [][]string{
		{},
		{"frobnicate"},
		{"save", "--bogus"},
		{"save", "extra"},
		{"list", "extra"},
		{"restore", "a", "b"},
		{"restore", "file.json", "--latest"},
		{"--socket-name", "a", "--socket-path", "/b", "list"},
		{"list", "--socket-name", "a", "--socket-path", "/b"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			if code, _, errOut := c.run(args...); code != exitUsage {
				t.Errorf("exit %d, want %d; stderr %q", code, exitUsage, errOut)
			}
		})
	}
	if code, _, _ := c.run("save", "-h"); code != exitOK {
		t.Errorf("-h: exit %d", code)
	}
}

func TestCommandsSorted(t *testing.T) {
	if !slices.IsSortedFunc(commands, func(a, b command) int { return strings.Compare(a.name, b.name) }) {
		t.Error("commands table is not sorted by name")
	}
}

func TestVersion(t *testing.T) {
	out := newCLI(t).mustRun("version")
	if !strings.HasPrefix(out, "tmux-sessions ") {
		t.Fatalf("version output %q", out)
	}
}

func TestBadConfigIsRuntimeError(t *testing.T) {
	c := newCLI(t)
	cfg := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfg, []byte("autosave = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := c.run("--config", cfg, "status")
	if code != exitRuntime || !strings.Contains(errOut, "autosave") {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
}

func TestSaveNothingIsAnError(t *testing.T) {
	s := testtmux.Start(t)
	c := newCLI(t)
	if code, _, _ := c.run("--socket-name", s.Name, "save"); code != exitRuntime {
		t.Fatalf("exit %d, want %d", code, exitRuntime)
	}
}

func TestRestoreUnreadableFileFails(t *testing.T) {
	s := testtmux.Start(t)
	c := newCLI(t)
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := c.run("--socket-name", s.Name, "restore", bad); code != exitRuntime {
		t.Fatalf("exit %d, want %d", code, exitRuntime)
	}
}

// The default restore must skip the running server's own saves and pick the
// last state of the previous server; --latest overrides.
func TestSaveListRestoreSelection(t *testing.T) {
	c := newCLI(t)
	dir := testtmux.TempDir(t)

	a := testtmux.Start(t)
	p := a.NewSession("work", dir, 80, 24)
	a.WaitForPaneCwd(p, dir)
	out := c.mustRun("save", "--socket-name", a.Name)
	if !strings.Contains(out, "saved 1 sessions, 1 panes") {
		t.Fatalf("save output %q", out)
	}
	firstSnap := latestFile(t, c.dir)

	// Only snapshots from the running server: nothing to restore.
	list := c.mustRun("list", "--socket-name", a.Name)
	if !strings.Contains(list, "(current)") || strings.Contains(list, "* ") || !strings.Contains(list, "nothing to pick") {
		t.Fatalf("list on the saving server:\n%s", list)
	}
	out = c.mustRun("restore", "--socket-name", a.Name)
	if !strings.Contains(out, "no snapshot from an earlier tmux server") {
		t.Fatalf("restore output %q", out)
	}
	if v, _ := a.Client.ServerOption(t.Context(), "@tmux-sessions-restored"); v != "1" {
		t.Fatalf("restored flag %q after no-op restore", v)
	}

	// A new server on the same socket.
	a.Restart()
	b := a
	b.NewSession("scratch", dir, 80, 24)
	list = c.mustRun("list", "--socket-name", b.Name)
	if strings.Contains(list, "(current)") || !markedLine(list, filepath.Base(firstSnap)) {
		t.Fatalf("list on a new server:\n%s", list)
	}
	out = c.mustRun("restore", "--socket-name", b.Name)
	if !strings.Contains(out, "restored 1 sessions from "+firstSnap) {
		t.Fatalf("restore output %q", out)
	}
	if _, err := b.Client.Run(t.Context(), "has-session", "-t", "=work"); err != nil {
		t.Fatalf("session not restored: %v", err)
	}

	// The new server saves (auto-save would); default restore still picks
	// the previous server's snapshot, --latest picks the new one.
	waitNextSecond(t, firstSnap)
	c.mustRun("save", "--socket-name", b.Name)
	secondSnap := latestFile(t, c.dir)
	if secondSnap == firstSnap {
		t.Fatal("second save did not write a new snapshot")
	}
	out = c.mustRun("restore", "--socket-name", b.Name)
	if !strings.Contains(out, "from "+firstSnap) || !strings.Contains(out, "left existing sessions alone: work") {
		t.Fatalf("default restore output %q", out)
	}
	out = c.mustRun("restore", "--latest", "--socket-name", b.Name)
	if !strings.Contains(out, "from "+secondSnap) {
		t.Fatalf("--latest restore output %q", out)
	}
	out = c.mustRun("restore", filepath.Base(firstSnap), "--socket-name", b.Name)
	if !strings.Contains(out, "from "+firstSnap) {
		t.Fatalf("restore FILE output %q", out)
	}

	status := c.mustRun("status", "--socket-name", b.Name)
	for _, want := range []string{"restored:    yes", "auto_save:     on", "auto_restore:  on", "save dir:      " + c.dir, "not found; using defaults"} {
		if !strings.Contains(status, want) {
			t.Errorf("status missing %q:\n%s", want, status)
		}
	}
}

func TestDirFlagOverridesConfig(t *testing.T) {
	c := newCLI(t)
	s := testtmux.Start(t)
	s.NewSession("x", testtmux.TempDir(t), 80, 24)
	other := t.TempDir()
	c.mustRun("--dir", other, "--socket-name", s.Name, "save")
	if entries, _ := (&snapshot.Store{Dir: other}).List(); len(entries) != 1 {
		t.Fatalf("--dir not used: %d snapshots in %s", len(entries), other)
	}
	if _, err := os.Stat(c.dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("default dir was written: %v", err)
	}
}

func latestFile(t *testing.T, dir string) string {
	t.Helper()
	entries, err := (&snapshot.Store{Dir: dir}).List()
	if err != nil || len(entries) == 0 {
		t.Fatalf("no snapshots in %s: %v", dir, err)
	}
	return entries[0].Path
}

// waitNextSecond waits until a save would get a different file name than
// path (names have one-second resolution).
func waitNextSecond(t *testing.T, path string) {
	testtmux.WaitFor(t, 3*time.Second, "next second", func() bool {
		return snapshot.FileName(time.Now()) != filepath.Base(path)
	})
}

func markedLine(list, name string) bool {
	return regexp.MustCompile(`(?m)^\*.*` + regexp.QuoteMeta(name) + `$`).MatchString(list)
}

// Two servers on different sockets share one save dir: each restores only
// its own socket's snapshots, even when the other's are newer.
func TestRestoreSelectionIsPerSocket(t *testing.T) {
	c := newCLI(t)
	dir := testtmux.TempDir(t)

	a := testtmux.Start(t)
	a.NewSession("main-work", dir, 80, 24)
	c.mustRun("save", "--socket-name", a.Name)
	aSnap := latestFile(t, c.dir)
	a.Restart()

	waitNextSecond(t, aSnap)
	other := testtmux.Start(t)
	other.NewSession("scratch-work", dir, 80, 24)
	c.mustRun("save", "--socket-name", other.Name)
	if latestFile(t, c.dir) == aSnap {
		t.Fatal("other server's save did not write a newer snapshot")
	}

	list := c.mustRun("list", "--socket-name", a.Name)
	if !markedLine(list, filepath.Base(aSnap)) || !strings.Contains(list, "(other socket ") {
		t.Fatalf("list on server A:\n%s", list)
	}
	for _, args := range [][]string{{"restore"}, {"restore", "--latest"}} {
		out := c.mustRun(append(args, "--socket-name", a.Name)...)
		if !strings.Contains(out, "from "+aSnap) {
			t.Errorf("%v on server A: %q, want it to use %s", args, out, aSnap)
		}
	}
	if sessionExists(a, "scratch-work") {
		t.Error("server A got the other socket's session")
	}
	// The other server only has its own running state saved.
	out := c.mustRun("restore", "--socket-name", other.Name)
	if !strings.Contains(out, "no snapshot from an earlier tmux server") || sessionExists(other, "main-work") {
		t.Errorf("restore on the other server: %q", out)
	}
}

func sessionExists(s *testtmux.Server, name string) bool {
	_, err := s.Client.Run(context.Background(), "has-session", "-t", "="+name)
	return err == nil
}

// --notify reports in the status line (tmux records it in the server's
// message log) and keeps stdout empty, which run-shell would otherwise show
// over the active pane.
func TestNotifyShowsMessageAndKeepsStdoutEmpty(t *testing.T) {
	s := testtmux.Start(t)
	// A shell still starting up changes the pane's command and window name,
	// and "nothing changed" needs two equal saves.
	s.WaitForShell(s.NewSession("x", testtmux.TempDir(t), 80, 24))
	c := newCLI(t)

	c.mustRun("save", "--socket-name", s.Name)
	if log := s.Run("show-messages"); strings.Contains(log, "display-message -d") {
		t.Fatalf("message shown without --notify:\n%s", log)
	}
	c.notifies(s, "✓ Saved 1 session, 1 pane", "save", "--dir", t.TempDir())
	c.notifies(s, "✓ Already saved, nothing changed", "save")
	c.notifies(s, "Nothing to restore", "restore")
	c.notifies(s, "✓ Nothing to restore, 1 already open", "restore", "--latest")

	s.Restart()
	c.notifies(s, "✓ Restored 1 session", "restore")
	if log := s.Run("show-messages"); !strings.Contains(log, "Restoring 1 session…") {
		t.Errorf("no progress message:\n%s", log)
	}
}

func TestNotifyRestoreQuotesWarning(t *testing.T) {
	c := newCLI(t)
	s := testtmux.Start(t)
	dir := filepath.Join(testtmux.TempDir(t), "gone")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	pane := s.NewSession("work", dir, 80, 24)
	s.WaitForPaneCwd(pane, dir)
	c.mustRun("save", "--socket-name", s.Name)
	s.Restart()
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	c.notifies(s, "! Restored 1 session, 2 warnings: work: session directory "+dir+" missing", "restore")
}

// notifies runs args with --notify and checks for msg in the message log.
func (c *cli) notifies(s *testtmux.Server, msg string, args ...string) {
	c.t.Helper()
	if out := c.mustRun(append(args, "--notify", "--socket-name", s.Name)...); out != "" {
		c.t.Errorf("%v --notify wrote to stdout: %q", args, out)
	}
	if log := s.Run("show-messages"); !strings.Contains(log, msg) {
		c.t.Errorf("%v: no %q in the message log:\n%s", args, msg, log)
	}
}

// A failure someone can see in the status line exits 0, so run-shell does
// not cover the pane with "returned 1". With nobody attached it exits 1.
func TestNotifyFailure(t *testing.T) {
	c := newCLI(t)
	s := testtmux.Start(t)
	s.NewSession("x", testtmux.TempDir(t), 80, 24)
	args := []string{"save", "--notify", "--socket-name", s.Name, "--config", "/nonexistent.toml"}
	if code, _, _ := c.run(args...); code != exitRuntime {
		t.Errorf("no client attached: exit %d, want %d", code, exitRuntime)
	}
	s.AttachControl("x")
	if code, _, _ := c.run(args...); code != exitOK {
		t.Errorf("client attached: exit %d, want %d", code, exitOK)
	}
	if log := s.Run("show-messages"); !strings.Contains(log, "✗ tmux-sessions save: read config") {
		t.Errorf("no failure message:\n%s", log)
	}
	if code, _, _ := c.run("save", "--socket-name", s.Name, "--config", "/nonexistent.toml"); code != exitRuntime {
		t.Errorf("without --notify: exit %d, want %d", code, exitRuntime)
	}
}

func TestBindingLeavesPaneAlone(t *testing.T) {
	b := newBootEnv(t, "")
	s := testtmux.Start(t)
	pane := s.NewSession("x", testtmux.TempDir(t), 80, 24)
	s.AttachControl("x")
	for _, dir := range []string{b.dir, b.cfgFile + "/not-a-dir"} { // success, failure
		s.Run("run-shell", "-t", pane, binPath+" save --notify --config "+b.cfgFile+" --dir "+dir)
		if mode := s.Display("#{pane_mode}", "-t", pane); mode != "" {
			t.Errorf("save to %s left the pane in %s", dir, mode)
		}
	}
	if log := s.Run("show-messages"); !strings.Contains(log, "✓ Saved 1 session") || !strings.Contains(log, "✗ tmux-sessions save:") {
		t.Errorf("messages missing:\n%s", log)
	}
}

func TestSaveClearsFailedIndicator(t *testing.T) {
	c := newCLI(t)
	s := testtmux.Start(t)
	s.NewSession("x", testtmux.TempDir(t), 80, 24)
	s.Run("set-option", "-s", daemon.StatusOption, daemon.StatusFailed)
	c.mustRun("save", "--socket-name", s.Name)
	if got := s.Display("#{" + daemon.StatusOption + "}"); got != "" {
		t.Errorf("indicator still %q after a manual save", got)
	}
}
