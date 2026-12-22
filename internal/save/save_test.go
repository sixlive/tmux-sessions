package save_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sixlive/tmux-sessions/internal/config"
	"github.com/sixlive/tmux-sessions/internal/procs"
	"github.com/sixlive/tmux-sessions/internal/save"
	"github.com/sixlive/tmux-sessions/internal/snapshot"
	"github.com/sixlive/tmux-sessions/internal/testtmux"
)

func testConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := config.Default(config.Env{Getenv: func(string) string { return "" }, Home: t.TempDir()})
	cfg.Dir = t.TempDir()
	return cfg
}

type detectFunc func(procs.Pane) *snapshot.Restore

func (f detectFunc) Detect(p procs.Pane) *snapshot.Restore { return f(p) }

func TestCaptureRecordsServerState(t *testing.T) {
	s := testtmux.Start(t)
	dir := testtmux.TempDir(t)
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	p0 := s.NewSession("work", dir, 120, 40)
	p1 := s.Split(p0, sub, true)
	s.Run("select-pane", "-t", p0, "-T", "")
	s.Run("select-pane", "-t", p1, "-T", "logs")
	s.Run("select-pane", "-t", p1)
	w2 := s.NewWindow("work", 4, sub, "named")
	s.Run("select-pane", "-t", w2, "-T", "x")
	s.Run("select-window", "-t", "=work:4")
	s.Run("select-window", "-t", "=work:0")
	s.WaitForPaneCwd(p0, dir)
	s.WaitForPaneCwd(p1, sub)
	s.WaitForPaneCwd(w2, sub)

	var seen []procs.Pane
	det := detectFunc(func(p procs.Pane) *snapshot.Restore {
		seen = append(seen, p)
		if p.CWD == sub && p.Target == "work:0.1" {
			return &snapshot.Restore{Kind: snapshot.KindCommand, Argv: []string{"top"}}
		}
		return nil
	})
	snap, warnings, err := save.Capture(t.Context(), s.Client, det, time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC))
	if err != nil || len(warnings) != 0 {
		t.Fatal(err, warnings)
	}

	if snap.Version != 1 || snap.SavedAt != time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) || snap.TmuxVersion == "" {
		t.Errorf("header: %+v", snap)
	}
	if pid := s.Display("#{pid}"); snap.Server.PID == 0 || pid != strconv.Itoa(snap.Server.PID) {
		t.Errorf("server pid %d, tmux says %s", snap.Server.PID, pid)
	}
	if snap.Server.StartTime == 0 {
		t.Error("server start_time not recorded")
	}
	if sock := s.Display("#{socket_path}"); snap.Server.SocketPath != sock || !strings.Contains(sock, s.Name) {
		t.Errorf("server socket_path %q, tmux says %q", snap.Server.SocketPath, sock)
	}
	if len(snap.Sessions) != 1 {
		t.Fatalf("sessions: %+v", snap.Sessions)
	}
	sess := snap.Sessions[0]
	if sess.Name != "work" || sess.Path != dir || sess.ActiveWindow != 0 || sess.LastWindow == nil || *sess.LastWindow != 4 {
		t.Errorf("session: %+v", sess)
	}
	if len(sess.Windows) != 2 {
		t.Fatalf("windows: %+v", sess.Windows)
	}
	w0, w4 := sess.Windows[0], sess.Windows[1]
	if w0.Index != 0 || !w0.AutomaticRename || !w0.Active || w0.Zoomed || w0.Layout == "" {
		t.Errorf("window 0: %+v", w0)
	}
	if w4.Index != 4 || w4.Name != "named" || w4.AutomaticRename || w4.Active {
		t.Errorf("window 4: %+v", w4)
	}
	if len(w0.Panes) != 2 {
		t.Fatalf("panes: %+v", w0.Panes)
	}
	a, b := w0.Panes[0], w0.Panes[1]
	if a.Index != 0 || a.Title != "" || a.CWD != dir || a.Active || a.Restore != nil || a.Command == "" {
		t.Errorf("pane 0 (empty title): %+v", a)
	}
	if b.Index != 1 || b.Title != "logs" || b.CWD != sub || !b.Active || b.Restore == nil || b.Restore.Argv[0] != "top" {
		t.Errorf("pane 1: %+v", b)
	}
	if len(seen) != 3 {
		t.Fatalf("detector saw %d panes, want 3", len(seen))
	}
	for _, p := range seen {
		if p.PID <= 0 {
			t.Errorf("detector got no pid: %+v", p)
		}
	}
}

// Moving between sessions changes nothing a snapshot holds, so it must not
// make the next save write a file.
func TestSwitchingSessionsIsNotAChange(t *testing.T) {
	s := testtmux.Start(t)
	dir := testtmux.TempDir(t)
	s.WaitForShell(s.NewSession("one", dir, 80, 24))
	s.WaitForShell(s.NewSession("two", dir, 80, 24))
	c := s.AttachControl("one")

	before, _, err := save.Capture(t.Context(), s.Client, procs.Noop{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s.Run("switch-client", "-c", c, "-t", "=two")
	after, _, err := save.Capture(t.Context(), s.Client, procs.Noop{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !snapshot.SameContent(before, after) {
		t.Errorf("snapshots differ after switching sessions:\n%+v\n%+v", before, after)
	}
}

func TestSaveWritesAndDedupes(t *testing.T) {
	s := testtmux.Start(t)
	dir := testtmux.TempDir(t)
	pane := s.NewSession("a", dir, 80, 24)
	// Save only once the pane has settled, or the second save sees a
	// changed command/window name and rightly writes a new snapshot.
	s.WaitForPaneCwd(pane, dir)
	s.WaitForShell(pane)
	cfg := testConfig(t)
	store := &snapshot.Store{Dir: cfg.Dir}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	opts := save.Options{Client: s.Client, Store: store, Config: cfg, Now: func() time.Time { return now }}

	res, err := save.Save(t.Context(), opts)
	if err != nil || !res.Written {
		t.Fatalf("first save: %+v %v", res, err)
	}
	got, err := snapshot.ReadFile(res.Path)
	if err != nil || got.Sessions[0].Name != "a" {
		t.Fatalf("saved file: %+v %v", got, err)
	}
	now = now.Add(time.Minute)
	res, err = save.Save(t.Context(), opts)
	if err != nil || res.Written {
		t.Fatalf("unchanged server must not write: %+v %v", res, err)
	}
}

func TestSaveRefusesZeroSessions(t *testing.T) {
	s := testtmux.Start(t)
	cfg := testConfig(t)
	store := &snapshot.Store{Dir: cfg.Dir}
	_, err := save.Save(t.Context(), save.Options{Client: s.Client, Store: store, Config: cfg})
	if !errors.Is(err, save.ErrNoSessions) {
		t.Fatalf("err = %v, want ErrNoSessions", err)
	}
	if entries, _ := store.List(); len(entries) != 0 {
		t.Fatalf("wrote %d snapshots", len(entries))
	}
}

func TestSaveDiscardsWhenServerChanges(t *testing.T) {
	s := testtmux.Start(t)
	dir := testtmux.TempDir(t)
	s.NewSession("a", dir, 80, 24)
	cfg := testConfig(t)
	store := &snapshot.Store{Dir: cfg.Dir}
	restarted := false
	det := detectFunc(func(procs.Pane) *snapshot.Restore {
		if !restarted {
			restarted = true
			s.Restart()
			s.NewSession("b", dir, 80, 24)
		}
		return nil
	})
	_, err := save.Save(t.Context(), save.Options{Client: s.Client, Store: store, Config: cfg, Detector: det})
	if !errors.Is(err, save.ErrServerChanged) {
		t.Fatalf("err = %v, want ErrServerChanged", err)
	}
	if entries, _ := store.List(); len(entries) != 0 {
		t.Fatalf("wrote %d snapshots", len(entries))
	}
}

func TestSaveFailsWithoutServer(t *testing.T) {
	s := testtmux.Start(t)
	s.Kill()
	cfg := testConfig(t)
	_, err := save.Save(t.Context(), save.Options{Client: s.Client, Store: &snapshot.Store{Dir: cfg.Dir}, Config: cfg})
	if err == nil {
		t.Fatal("want error with no server")
	}
}

// A directory with a newline splits the pane's record in two. That pane is
// left out with a warning; everything else is saved.
func TestSaveSkipsMalformedRecords(t *testing.T) {
	s := testtmux.Start(t)
	dir := testtmux.TempDir(t)
	broken := filepath.Join(dir, "bad\ndir")
	if err := os.Mkdir(broken, 0o755); err != nil {
		t.Fatal(err)
	}
	s.WaitForPaneCwd(s.NewSession("alpha", dir, 80, 24), dir)
	s.WaitForPaneCwd(s.NewSession("broken", broken, 80, 24), broken)
	s.WaitForPaneCwd(s.NewSession("zulu", dir, 80, 24), dir)
	cfg := testConfig(t)

	res, err := save.Save(t.Context(), save.Options{Client: s.Client, Store: &snapshot.Store{Dir: cfg.Dir}, Config: cfg})
	if err != nil || !res.Written {
		t.Fatalf("save: %+v %v", res, err)
	}
	var names []string
	for _, sess := range res.Snapshot.Sessions {
		names = append(names, sess.Name)
	}
	if !slices.Equal(names, []string{"alpha", "zulu"}) {
		t.Errorf("saved sessions %q, want alpha and zulu", names)
	}
	if len(res.Warnings) == 0 || !strings.Contains(res.Warnings[0], `session "broken"`) {
		t.Errorf("warnings %q, want one naming session \"broken\"", res.Warnings)
	}
}
