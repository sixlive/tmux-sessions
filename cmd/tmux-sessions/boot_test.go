package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sixlive/tmux-sessions/internal/daemon"
	"github.com/sixlive/tmux-sessions/internal/snapshot"
	"github.com/sixlive/tmux-sessions/internal/testtmux"
	"github.com/sixlive/tmux-sessions/internal/tmux"
)

var (
	binDir  string
	binPath string
)

// TestMain builds the real executable once; boot and daemon spawn it.
func TestMain(m *testing.M) {
	code := func() int {
		dir, err := os.MkdirTemp("", "tmux-sessions-bin-")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer os.RemoveAll(dir)
		binDir = dir
		binPath = filepath.Join(dir, "tmux-sessions")
		if out, err := exec.Command("go", "build", "-o", binPath, ".").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "build failed: %v\n%s", err, out)
			return 1
		}
		return m.Run()
	}()
	os.Exit(code)
}

// bootEnv is an isolated setup: save dir, config file and a tmux.conf whose
// run-shell calls boot.
type bootEnv struct {
	t       *testing.T
	dir     string
	cfgFile string
}

func newBootEnv(t *testing.T, cfgText string) *bootEnv {
	t.Helper()
	root := testtmux.TempDir(t)
	b := &bootEnv{t: t, dir: filepath.Join(root, "save"), cfgFile: filepath.Join(root, "config.toml")}
	if err := os.WriteFile(b.cfgFile, []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	return b
}

func (b *bootEnv) bootArgs() string {
	return fmt.Sprintf("%s boot --dir %s --config %s", binPath, b.dir, b.cfgFile)
}

// server is a tmux server started by `tmux -L name -f conf start-server`.
type server struct {
	t      *testing.T
	name   string
	client *tmux.Client
}

// serverOpts configures newServer.
type serverOpts struct {
	name string // -L socket name; generated when empty
	// exitEmpty leaves tmux's default exit-empty on, so a server with no
	// sessions exits as soon as its config has run.
	exitEmpty bool
}

func (b *bootEnv) newServer(o serverOpts) *server {
	b.t.Helper()
	testtmux.Require(b.t)
	name := o.name
	if name == "" {
		name = testtmux.UniqueName("boot")
	}
	env := append(testtmux.Env(), livenessEnv+"=200ms")
	conf := filepath.Join(b.t.TempDir(), "tmux.conf")
	text := "set -g default-shell /bin/sh\nrun-shell '" + b.bootArgs() + "'\n"
	if !o.exitEmpty {
		text = "set -s exit-empty off\n" + text
	}
	if err := os.WriteFile(conf, []byte(text), 0o600); err != nil {
		b.t.Fatal(err)
	}
	s := &server{t: b.t, name: name, client: &tmux.Client{SocketName: name, ConfigFile: conf, Env: env}}
	b.t.Cleanup(func() {
		_, _ = s.client.Run(context.Background(), "kill-server")
		b.killDaemons()
		// kill-server leaves the socket file behind.
		_ = os.Remove(socketFile(name))
	})
	return s
}

// run runs a tmux command on s and fails the test on error.
func (s *server) run(args ...string) string {
	s.t.Helper()
	out, err := s.client.Run(context.Background(), args...)
	if err != nil {
		s.t.Fatalf("tmux %s: %v", strings.Join(args, " "), err)
	}
	return out
}

// start runs start-server and returns how long it took.
func (s *server) start() time.Duration {
	s.t.Helper()
	t0 := time.Now()
	s.run("start-server")
	return time.Since(t0)
}

func (s *server) gone() bool {
	_, err := s.client.Run(context.Background(), "list-sessions")
	return tmux.IsNoServer(err)
}

func (s *server) kill() {
	s.t.Helper()
	_, _ = s.client.Run(context.Background(), "kill-server")
	testtmux.WaitFor(s.t, 5*time.Second, "server to exit", s.gone)
}

func (s *server) hasSession(name string) bool {
	_, err := s.client.Run(context.Background(), "has-session", "-t", "="+name)
	return err == nil
}

func (s *server) info() tmux.ServerInfo {
	s.t.Helper()
	srv, err := s.client.Server(context.Background())
	if err != nil {
		s.t.Fatal(err)
	}
	return srv
}

func (s *server) lockPath(b *bootEnv) string {
	s.t.Helper()
	srv := s.info()
	return daemon.LockPath(b.dir, srv.SocketPath, srv.PID)
}

// daemonPID waits for a daemon to hold the lock for s's current server.
func (s *server) daemonPID(b *bootEnv) int {
	s.t.Helper()
	path := s.lockPath(b)
	var pid int
	testtmux.WaitFor(s.t, 5*time.Second, "daemon lock", func() bool {
		p, held, _ := daemon.Held(path)
		pid = p
		return held && p > 0
	})
	return pid
}

// killDaemons stops every daemon holding a lock in the test's save dir.
func (b *bootEnv) killDaemons() {
	locks, _ := filepath.Glob(filepath.Join(b.dir, "daemon-*.lock"))
	for _, l := range locks {
		if pid, held, _ := daemon.Held(l); held && pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func (b *bootEnv) log() string {
	out, _ := os.ReadFile(daemon.LogPath(b.dir))
	return string(out)
}

func (b *bootEnv) snapshots() []snapshot.Entry {
	entries, _ := (&snapshot.Store{Dir: b.dir}).List()
	return entries
}

// spawnLines counts the times boot started a daemon. Boot writes the line
// before it returns, so the count is final once run-shell has returned.
func (b *bootEnv) spawnLines() int {
	return strings.Count(b.log(), "starting daemon for server")
}

// saveFromEarlierServer leaves a snapshot with session "work" from a server
// on socket name that is then killed, like the previous tmux run.
func (b *bootEnv) saveFromEarlierServer(name string) {
	b.t.Helper()
	a := testtmux.Start(b.t, testtmux.WithSocketName(name))
	a.NewSession("work", testtmux.TempDir(b.t), 80, 24)
	var out, errOut strings.Builder
	code := run(b.t.Context(), []string{"--socket-name", a.Name, "--dir", b.dir, "--config", b.cfgFile, "save"}, &out, &errOut,
		func(string) string { return "" })
	if code != 0 {
		b.t.Fatalf("save: exit %d: %s%s", code, out.String(), errOut.String())
	}
	a.Kill()
}

const fastCfg = "auto_save = true\nauto_restore = true\nsave_interval = \"1s\"\nboot_window = \"30s\"\n"

// The spec's core integration test: start-server with the boot line returns
// promptly, restores, and leaves a daemon holding the lock.
func TestBootRestoresAndStartsDaemon(t *testing.T) {
	b := newBootEnv(t, fastCfg)
	name := testtmux.UniqueName("boot")
	b.saveFromEarlierServer(name)
	before := len(b.snapshots())

	s := b.newServer(serverOpts{name: name})
	// A daemon that inherits run-shell's pipes makes start-server hang until
	// the daemon exits, i.e. indefinitely, so a generous bound still catches
	// it without flaking when -race and parallel packages load the machine
	// (1.1s was observed for a boot that restores).
	const bootDeadline = 5 * time.Second
	if took := s.start(); took > bootDeadline {
		t.Fatalf("start-server took %s; boot must return promptly and not hold run-shell's pipes", took)
	}
	if !s.hasSession("work") {
		t.Fatal("session not restored when start-server returned")
	}
	if v, _ := s.client.ServerOption(t.Context(), "@tmux-sessions-restored"); v != "1" {
		t.Errorf("restored flag = %q", v)
	}
	pid := s.daemonPID(b)
	if !daemon.PIDAlive(pid) {
		t.Errorf("daemon pid %d not alive", pid)
	}

	// status reports it
	var out strings.Builder
	run(t.Context(), []string{"--socket-name", s.name, "--dir", b.dir, "--config", b.cfgFile, "status"}, &out, &out,
		func(string) string { return "" })
	if !strings.Contains(out.String(), fmt.Sprintf("daemon:        running (pid %d)", pid)) {
		t.Errorf("status:\n%s", out.String())
	}

	// The daemon saves periodically.
	testtmux.WaitFor(t, 8*time.Second, "periodic save", func() bool { return len(b.snapshots()) > before })
	testtmux.WaitFor(t, 3*time.Second, "save line in daemon log", func() bool {
		return strings.Contains(b.log(), "periodic save wrote")
	})
	for path, want := range map[string]os.FileMode{b.dir: 0o700, daemon.LogPath(b.dir): 0o600, s.lockPath(b): 0o600} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s: mode %v, want %v", path, fi.Mode().Perm(), want)
		}
	}
}

func TestBootTwiceDoesNotRestoreOrSpawnAgain(t *testing.T) {
	b := newBootEnv(t, fastCfg)
	name := testtmux.UniqueName("boot")
	b.saveFromEarlierServer(name)
	s := b.newServer(serverOpts{name: name})
	s.start()
	pid := s.daemonPID(b)

	s.run("kill-session", "-t", "=work")
	s.run("run-shell", b.bootArgs())
	if s.hasSession("work") {
		t.Error("second boot restored again")
	}
	if n := b.spawnLines(); n != 1 {
		t.Errorf("boot started a daemon %d times, want 1:\n%s", n, b.log())
	}
	if p, held, _ := daemon.Held(s.lockPath(b)); !held || p != pid {
		t.Errorf("lock holder = %d (held %v), want original %d", p, held, pid)
	}
}

func TestBootRespectsBootWindow(t *testing.T) {
	b := newBootEnv(t, "auto_restore = true\nboot_window = \"1ns\"\nauto_save = false\n")
	name := testtmux.UniqueName("boot")
	b.saveFromEarlierServer(name)
	s := b.newServer(serverOpts{name: name})
	s.start()
	if s.hasSession("work") {
		t.Error("restored outside the boot window")
	}
	if v, _ := s.client.ServerOption(t.Context(), "@tmux-sessions-restored"); v != "1" {
		t.Errorf("restored flag = %q, want set even without restore", v)
	}
}

func TestBootAutoSaveOffStartsNoDaemon(t *testing.T) {
	b := newBootEnv(t, "auto_save = false\n")
	s := b.newServer(serverOpts{})
	s.start()
	// Boot opens the log before it starts a daemon, and it has returned.
	if _, err := os.Stat(daemon.LogPath(b.dir)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("daemon log exists (err %v):\n%s", err, b.log())
	}
}

// The `ts` flow with tmux's default exit-empty on: start-server runs boot,
// then exits because it has no sessions; `tmux new-session` then starts a
// second server on the same socket, which must end up with a working
// daemon.
func TestBootWithExitEmptyServesTheNextServer(t *testing.T) {
	b := newBootEnv(t, "auto_save = true\nauto_restore = false\nsave_interval = \"1s\"\n")
	s := b.newServer(serverOpts{name: testtmux.UniqueName("boot-ts"), exitEmpty: true})
	s.start()
	testtmux.WaitFor(t, 5*time.Second, "empty server to exit", s.gone)

	s.run("new-session", "-d", "-s", "main", "-x", "80", "-y", "24")
	srv := s.info()
	pid := s.daemonPID(b)
	if !daemon.PIDAlive(pid) {
		t.Fatalf("daemon %d for the second server is not alive", pid)
	}
	testtmux.WaitFor(t, 8*time.Second, "a save of the second server", func() bool {
		for _, e := range b.snapshots() {
			if snap, err := snapshot.ReadFile(e.Path); err == nil && snap.Server.PID == srv.PID {
				return true
			}
		}
		return false
	})
}

// ts flow: server A starts (daemon A) and dies, a new server B starts on the
// same socket name; A's daemon may still be alive but must not block B's.
func TestStaleDaemonDoesNotBlockNewServer(t *testing.T) {
	b := newBootEnv(t, fastCfg)
	name := testtmux.UniqueName("boot-reuse")
	a := b.newServer(serverOpts{name: name})
	a.start()
	pidA := a.daemonPID(b)
	// Freeze daemon A so it cannot notice the death before B starts.
	if err := syscall.Kill(pidA, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pidA, syscall.SIGKILL) })
	a.kill()

	bsrv := b.newServer(serverOpts{name: name})
	bsrv.start()
	pidB := bsrv.daemonPID(b)
	if pidB == pidA {
		t.Fatalf("new server's lock is held by the old daemon %d", pidA)
	}
	if !daemon.PIDAlive(pidB) {
		t.Errorf("daemon %d for the new server is not alive", pidB)
	}
}

// startDaemonProc runs `daemon` directly as a child so the test can signal
// and wait for it.
func (b *bootEnv) startDaemonProc(s *server) *exec.Cmd {
	b.t.Helper()
	cmd := exec.Command(binPath, "--socket-name", s.name, "--dir", b.dir, "--config", b.cfgFile, "daemon")
	cmd.Env = append(testtmux.Env(), livenessEnv+"=200ms")
	logf, err := os.Create(filepath.Join(b.t.TempDir(), "daemon.out"))
	if err != nil {
		b.t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

func waitExit(t *testing.T, cmd *exec.Cmd, within time.Duration) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		t.Fatalf("process did not exit within %s", within)
		return nil
	}
}

func TestDaemonExitsWhenServerDies(t *testing.T) {
	b := newBootEnv(t, "auto_save = false\nsave_interval = \"1h\"\n")
	s := b.newServer(serverOpts{})
	s.start()
	s.run("new-session", "-d", "-s", "x")
	cmd := b.startDaemonProc(s)
	s.daemonPID(b)
	s.kill()
	if err := waitExit(t, cmd, 5*time.Second); err != nil {
		t.Errorf("daemon exit: %v", err)
	}
	if len(b.snapshots()) != 0 {
		t.Error("daemon saved after its server died")
	}
}

// A signal (logout, shutdown) must not trigger a save: programs are
// mid-exit then, and that damaged state would be what the next boot
// restores.
func TestDaemonDoesNotSaveOnSIGTERM(t *testing.T) {
	b := newBootEnv(t, "auto_save = false\nsave_interval = \"1h\"\n")
	s := b.newServer(serverOpts{})
	s.start()
	s.run("new-session", "-d", "-s", "x")
	cmd := b.startDaemonProc(s)
	s.daemonPID(b)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := waitExit(t, cmd, 5*time.Second); err != nil {
		t.Errorf("daemon exit: %v", err)
	}
	if n := len(b.snapshots()); n != 0 {
		t.Errorf("%d snapshots after SIGTERM, want 0", n)
	}
}

func TestSecondDaemonExitsQuietly(t *testing.T) {
	b := newBootEnv(t, "auto_save = false\nsave_interval = \"1h\"\n")
	s := b.newServer(serverOpts{})
	s.start()
	b.startDaemonProc(s)
	s.daemonPID(b)
	second := b.startDaemonProc(s)
	if err := waitExit(t, second, 5*time.Second); err != nil {
		t.Errorf("second daemon exit: %v", err)
	}
}

// socketFile is where tmux puts a -L socket: $TMUX_TMPDIR (default /tmp)
// /tmux-<uid>/<name>.
func socketFile(name string) string {
	dir := os.Getenv("TMUX_TMPDIR")
	if dir == "" {
		dir = "/tmp"
	}
	return filepath.Join(dir, fmt.Sprintf("tmux-%d", os.Getuid()), name)
}
