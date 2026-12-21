package restore_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sixlive/tmux-sessions/internal/config"
	"github.com/sixlive/tmux-sessions/internal/procs"
	"github.com/sixlive/tmux-sessions/internal/restore"
	"github.com/sixlive/tmux-sessions/internal/save"
	"github.com/sixlive/tmux-sessions/internal/snapshot"
	"github.com/sixlive/tmux-sessions/internal/testtmux"
)

const (
	baseIndexOne = "set -g base-index 1\nset -g pane-base-index 1\n"
	renumber     = "set -g renumber-windows on\n"
)

type detectFunc func(procs.Pane) *snapshot.Restore

func (f detectFunc) Detect(p procs.Pane) *snapshot.Restore { return f(p) }

type dirs struct{ alpha, beta, src, logs, docs string }

func makeDirs(t *testing.T) dirs {
	t.Helper()
	root := testtmux.TempDir(t)
	d := dirs{
		alpha: filepath.Join(root, "alpha"),
		beta:  filepath.Join(root, "beta dir"),
		src:   filepath.Join(root, "alpha", "src"),
		logs:  filepath.Join(root, "logs"),
		docs:  filepath.Join(root, "docs#1"),
	}
	for _, p := range []string{d.alpha, d.beta, d.src, d.logs, d.docs} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// buildFixture creates two sessions covering everything restore must bring
// back: non-contiguous window indexes, a custom split layout, a zoomed
// window, an alternate window, automatic-rename off with a custom name, and
// pane titles including the empty string. base is the server's base-index.
func buildFixture(s *testtmux.Server, d dirs, base int) {
	p0 := s.NewSession("alpha", d.alpha, 160, 45)
	// Window base: custom three-pane layout, custom name, empty title first.
	s.Run("rename-window", "-t", p0, "editor ##1")
	p1 := s.Split(p0, d.src, true)
	p2 := s.Split(p1, d.logs, false)
	s.Run("resize-pane", "-t", p0, "-x", "50")
	s.Run("resize-pane", "-t", p2, "-y", "12")
	s.Run("select-pane", "-t", p0, "-T", "")
	s.Run("select-pane", "-t", p1, "-T", "build ##{pane_id} x")
	s.Run("select-pane", "-t", p2, "-T", "logs")
	s.Run("select-pane", "-t", p1)

	// Window base+3: automatic-rename on, two panes, zoomed.
	q0 := s.NewWindow("alpha", base+3, d.src, "")
	q1 := s.Split(q0, d.docs, false)
	s.Run("select-pane", "-t", q0, "-T", "top")
	s.Run("select-pane", "-t", q1, "-T", "")
	s.Run("resize-pane", "-Z", "-t", q1)

	// Window base+7: single pane.
	r0 := s.NewWindow("alpha", base+7, d.docs, "notes")
	s.Run("select-pane", "-t", r0, "-T", "n")

	// Active window base+3, alternate (last) window base.
	s.Run("select-window", "-t", fmt.Sprintf("=alpha:%d", base))
	s.Run("select-window", "-t", fmt.Sprintf("=alpha:%d", base+3))

	b0 := s.NewSession("beta", d.beta, 100, 30)
	s.Run("select-pane", "-t", b0, "-T", "")

	for pane, dir := range map[string]string{p0: d.alpha, p1: d.src, p2: d.logs, q0: d.src, q1: d.docs, r0: d.docs, b0: d.beta} {
		s.WaitForPaneCwd(pane, dir)
	}
}

func testConfig() config.Config {
	return config.Default(config.Env{Getenv: func(string) string { return "" }, Home: "/nonexistent"})
}

func saveTo(t *testing.T, s *testtmux.Server, dir string, det procs.Detector) *snapshot.Snapshot {
	t.Helper()
	if det == nil {
		det = procs.Noop{}
	}
	cfg := testConfig()
	cfg.Dir = dir
	res, err := save.Save(t.Context(), save.Options{Client: s.Client, Store: &snapshot.Store{Dir: dir}, Detector: det, Config: cfg})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	return res.Snapshot
}

func restoreOnto(t *testing.T, s *testtmux.Server, snap *snapshot.Snapshot, home string) restore.Result {
	t.Helper()
	res, err := restore.Restore(t.Context(), snap, restore.Options{Client: s.Client, Home: home})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	return res
}

// comparable strips what legitimately differs between servers: pane ids in
// layouts, the running command name, and names tmux derives itself while
// automatic-rename is on. Pane indexes and the last-pane marker in layouts
// are kept.
func comparable(snap *snapshot.Snapshot) []snapshot.Session {
	out := make([]snapshot.Session, len(snap.Sessions))
	for i, s := range snap.Sessions {
		s.Windows = slices.Clone(s.Windows)
		for j, w := range s.Windows {
			w.Layout = testtmux.NormalizeLayout(w.Layout)
			if w.AutomaticRename {
				w.Name = ""
			}
			w.Panes = slices.Clone(w.Panes)
			for k := range w.Panes {
				w.Panes[k].Command = ""
			}
			s.Windows[j] = w
		}
		out[i] = s
	}
	return out
}

// waitForSameState polls the restored server until it captures the same
// state as want, since pane cwds appear as shells start.
func waitForSameState(t *testing.T, s *testtmux.Server, want *snapshot.Snapshot) *snapshot.Snapshot {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, _, err := save.Capture(t.Context(), s.Client, procs.Noop{}, time.Now())
		if err == nil && reflect.DeepEqual(comparable(got), comparable(want)) {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("restored state differs (err %v)\n got: %s\nwant: %s", err, dump(got), dump(want))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func dump(s *snapshot.Snapshot) string {
	if s == nil {
		return "<nil>"
	}
	b, _ := snapshot.Marshal(&snapshot.Snapshot{Version: 1, Sessions: comparable(s), Client: s.Client})
	return string(b)
}

func TestRoundTrip(t *testing.T) {
	cases := []struct {
		name          string
		saveConfig    string
		restoreConfig string
		base          int
		paneBase      int
	}{
		// Window indexes are restored as saved; pane indexes follow the
		// restoring server's pane-base-index.
		{"default indexes", "", "", 0, 0},
		{"base-index 1", baseIndexOne, baseIndexOne, 1, 1},
		{"base-index 1 onto base-index 0", baseIndexOne, "", 1, 0},
		// Restore creates and kills windows, which renumbering would shift.
		{"renumber-windows", renumber, renumber, 0, 0},
		{"renumber-windows, base-index 1 onto 0", baseIndexOne + renumber, renumber, 1, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := makeDirs(t)
			a := testtmux.Start(t, testtmux.WithConfig(tc.saveConfig))
			buildFixture(a, d, tc.base)
			saved := saveTo(t, a, t.TempDir(), nil)
			a.Kill()

			b := testtmux.Start(t, testtmux.WithConfig(tc.restoreConfig))
			res := restoreOnto(t, b, saved, t.TempDir())
			if len(res.Warnings) != 0 {
				t.Errorf("unexpected warnings: %q", res.Warnings)
			}
			if !slices.Equal(res.Created, []string{"alpha", "beta"}) {
				t.Errorf("created %v", res.Created)
			}
			want := saved
			if tc.paneBase != tc.base {
				want = withPaneBase(saved, tc.paneBase)
			}
			got := waitForSameState(t, b, want)

			// Check against what the fixture built, not only against the
			// first capture.
			alpha := got.Sessions[0]
			var idx []int
			for _, w := range alpha.Windows {
				idx = append(idx, w.Index)
			}
			if want := []int{tc.base, tc.base + 3, tc.base + 7}; !slices.Equal(idx, want) {
				t.Errorf("window indexes %v, want %v", idx, want)
			}
			if alpha.Path != d.alpha || alpha.ActiveWindow != tc.base+3 || alpha.LastWindow == nil || *alpha.LastWindow != tc.base {
				t.Errorf("alpha session state: %+v", alpha)
			}
			editor := alpha.Windows[0]
			if editor.Name != "editor #1" || editor.AutomaticRename || len(editor.Panes) != 3 {
				t.Errorf("editor window: %+v", editor)
			}
			if p := editor.Panes[0]; p.Title != "" || p.CWD != d.alpha {
				t.Errorf("empty-title pane: %+v", p)
			}
			if p := editor.Panes[1]; p.Title != "build #{pane_id} x" || !p.Active || p.CWD != d.src {
				t.Errorf("titled pane: %+v", p)
			}
			if w := alpha.Windows[1]; !w.Zoomed || !w.AutomaticRename || len(w.Panes) != 2 || !w.Panes[1].Active {
				t.Errorf("zoomed window: %+v", w)
			}
			if got := b.Display("#{automatic-rename}", "-t", fmt.Sprintf("=alpha:%d", tc.base)); got != "0" {
				t.Errorf("automatic-rename on editor window = %q, want 0", got)
			}
			if v, _ := b.Client.ServerOption(t.Context(), restore.RestoredOption); v != "1" {
				t.Errorf("%s = %q, want 1", restore.RestoredOption, v)
			}
		})
	}
}

// withPaneBase renumbers saved pane indexes from base, in the panes and in
// the layout, as a server with that pane-base-index will number them.
func withPaneBase(snap *snapshot.Snapshot, base int) *snapshot.Snapshot {
	out := *snap
	out.Sessions = slices.Clone(snap.Sessions)
	for i, s := range out.Sessions {
		s.Windows = slices.Clone(s.Windows)
		for j, w := range s.Windows {
			shift := base - w.Panes[0].Index
			w.Layout = layoutPaneIndex.ReplaceAllStringFunc(w.Layout, func(m string) string {
				n, _ := strconv.Atoi(strings.TrimPrefix(m, `"i":`))
				return `"i":` + strconv.Itoa(n+shift)
			})
			w.Panes = slices.Clone(w.Panes)
			for k := range w.Panes {
				w.Panes[k].Index = base + k
			}
			s.Windows[j] = w
		}
		out.Sessions[i] = s
	}
	return &out
}

var layoutPaneIndex = regexp.MustCompile(`"i":\d+`)

// Regression for tmux-resurrect's bug: an empty pane title shifted later
// fields, so the pane came back in $HOME.
func TestEmptyTitleKeepsDirectory(t *testing.T) {
	dir := testtmux.TempDir(t)
	work := filepath.Join(dir, "project")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	a := testtmux.Start(t)
	p := a.NewSession("s", dir, 80, 24)
	a.Run("send-keys", "-t", p, "cd '"+work+"'", "Enter")
	a.WaitForPaneCwd(p, work)
	a.Run("select-pane", "-t", p, "-T", "")
	saved := saveTo(t, a, t.TempDir(), nil)
	if pane := saved.Sessions[0].Windows[0].Panes[0]; pane.Title != "" || pane.CWD != work {
		t.Fatalf("saved pane: %+v", pane)
	}
	a.Kill()

	b := testtmux.Start(t)
	restoreOnto(t, b, saved, t.TempDir())
	b.WaitForPaneCwd("=s:0.0", work)
	if title := b.Display("#{pane_title}", "-t", "=s:0.0"); title != "" {
		t.Fatalf("title = %q, want empty", title)
	}
}

func TestMissingDirectoriesFallBackWithWarning(t *testing.T) {
	d := makeDirs(t)
	a := testtmux.Start(t)
	p0 := a.NewSession("gamma", d.alpha, 100, 30)
	p1 := a.Split(p0, d.logs, false)
	p2 := a.NewWindow("gamma", 2, d.docs, "")
	a.WaitForPaneCwd(p1, d.logs)
	a.WaitForPaneCwd(p2, d.docs)
	o0 := a.NewSession("orphan", d.beta, 100, 30)
	a.WaitForPaneCwd(o0, d.beta)
	saved := saveTo(t, a, t.TempDir(), nil)
	a.Kill()

	// Pane dir gone: falls back to the session path. Session path gone
	// too: falls back to home.
	for _, p := range []string{d.logs, d.docs, d.beta} {
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
	}
	home := testtmux.TempDir(t)
	b := testtmux.Start(t)
	res := restoreOnto(t, b, saved, home)

	b.WaitForPaneCwd("=gamma:0.1", d.alpha)
	b.WaitForPaneCwd("=gamma:2.0", d.alpha)
	b.WaitForPaneCwd("=orphan:0.0", home)
	for _, want := range []string{
		"gamma:0.1: directory " + d.logs + " missing; using " + d.alpha,
		"gamma:2.0: directory " + d.docs + " missing; using " + d.alpha,
		"orphan:0.0: directory " + d.beta + " missing; using " + home,
	} {
		if !slices.Contains(res.Warnings, want) {
			t.Errorf("missing warning %q in %q", want, res.Warnings)
		}
	}
	for _, w := range res.Warnings {
		if strings.Contains(w, "gamma:0.0") {
			t.Errorf("pane with existing dir warned: %q", w)
		}
	}
}

func TestExistingSessionsLeftAlone(t *testing.T) {
	d := makeDirs(t)
	a := testtmux.Start(t)
	buildFixture(a, d, 0)
	saved := saveTo(t, a, t.TempDir(), nil)
	a.Kill()

	b := testtmux.Start(t)
	existing := b.NewSession("alpha", d.beta, 80, 24)
	b.Run("select-pane", "-t", existing, "-T", "mine")
	res := restoreOnto(t, b, saved, t.TempDir())
	if !slices.Equal(res.Skipped, []string{"alpha"}) || !slices.Equal(res.Created, []string{"beta"}) {
		t.Fatalf("skipped %v created %v", res.Skipped, res.Created)
	}
	if n := b.Display("#{session_windows}", "-t", "=alpha:"); n != "1" {
		t.Errorf("existing alpha has %s windows, want 1 (untouched)", n)
	}
	if title := b.Display("#{pane_title}", "-t", existing); title != "mine" {
		t.Errorf("existing pane title changed to %q", title)
	}

	// Everything already there: nothing changes, flag still set.
	b.Run("set-option", "-s", "-u", restore.RestoredOption)
	res = restoreOnto(t, b, saved, t.TempDir())
	if len(res.Created) != 0 || len(res.Skipped) != 2 {
		t.Fatalf("second restore: %+v", res)
	}
	if v, _ := b.Client.ServerOption(t.Context(), restore.RestoredOption); v != "1" {
		t.Errorf("%s = %q after no-op restore, want 1", restore.RestoredOption, v)
	}
}

// savedWithClient saves the fixture with a client on beta (last: alpha).
func savedWithClient(t *testing.T, d dirs) *snapshot.Snapshot {
	t.Helper()
	a := testtmux.Start(t)
	buildFixture(a, d, 0)
	ca := a.AttachControl("alpha")
	a.Run("switch-client", "-c", ca, "-t", "=beta")
	saved := saveTo(t, a, t.TempDir(), nil)
	if saved.Client == nil || saved.Client.Session != "beta" || saved.Client.LastSession != "alpha" {
		t.Fatalf("saved client %+v", saved.Client)
	}
	a.Kill()
	return saved
}

func clientState(s *testtmux.Server) [][]string {
	return s.Query([]string{"#{client_name}", "#{client_session}", "#{client_last_session}"}, "list-clients")
}

func sessionExists(s *testtmux.Server, name string) bool {
	_, err := s.Client.Run(context.Background(), "has-session", "-t", "="+name)
	return err == nil
}

func TestClientSwitchedToSavedSession(t *testing.T) {
	d := makeDirs(t)
	saved := savedWithClient(t, d)

	b := testtmux.Start(t)
	b.NewSession("scratch", d.alpha, 80, 24)
	cb := b.AttachControl("scratch")
	restoreOnto(t, b, saved, t.TempDir())
	got := clientState(b)
	if len(got) != 1 || got[0][0] != cb || got[0][1] != "beta" || got[0][2] != "alpha" {
		t.Fatalf("client after restore: %q", got)
	}
	if !sessionExists(b, "scratch") {
		t.Fatal("named session the client came from was killed")
	}
}

// `tmux` with no arguments makes session "0"; restoring from it must not
// leave that throwaway session behind.
func TestAutoCreatedPlaceholderRemoved(t *testing.T) {
	d := makeDirs(t)
	saved := savedWithClient(t, d)

	b := testtmux.Start(t)
	p := b.NewSession("0", d.alpha, 80, 24)
	b.WaitForPaneCwd(p, d.alpha)
	b.AttachControl("0")
	restoreOnto(t, b, saved, t.TempDir())
	if sessionExists(b, "0") {
		t.Fatal("placeholder session 0 still exists")
	}
	if got := clientState(b); len(got) != 1 || got[0][1] != "beta" {
		t.Fatalf("client after restore: %q", got)
	}
}

func TestNonPlaceholderSessionsNeverKilled(t *testing.T) {
	d := makeDirs(t)
	saved := savedWithClient(t, d)
	cases := []struct {
		name  string
		setup func(t *testing.T, b *testtmux.Server) string
	}{
		{"named session", func(t *testing.T, b *testtmux.Server) string {
			b.NewSession("work", d.alpha, 80, 24)
			return "work"
		}},
		{"numeric with two panes", func(t *testing.T, b *testtmux.Server) string {
			b.Split(b.NewSession("0", d.alpha, 80, 24), d.alpha, true)
			return "0"
		}},
		{"numeric with two windows", func(t *testing.T, b *testtmux.Server) string {
			b.NewSession("0", d.alpha, 80, 24)
			b.NewWindow("0", 1, d.alpha, "")
			return "0"
		}},
		{"numeric with a background job", func(t *testing.T, b *testtmux.Server) string {
			p := b.NewSession("0", d.alpha, 80, 24)
			b.WaitForPaneCwd(p, d.alpha)
			pidFile := filepath.Join(testtmux.TempDir(t), "pid")
			b.Run("send-keys", "-t", p, "-l", fmt.Sprintf("sleep 300 & echo $! > '%s'", pidFile))
			b.Run("send-keys", "-t", p, "Enter")
			var pid int
			testtmux.WaitFor(t, 5*time.Second, "background sleep to start", func() bool {
				data, err := os.ReadFile(pidFile)
				if err != nil {
					return false
				}
				pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
				return err == nil
			})
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
			// /bin/sh is bash on macOS and dash on Debian.
			if cmd := b.Display("#{pane_current_command}", "-t", p); !slices.Contains([]string{"sh", "bash", "dash"}, cmd) {
				t.Fatalf("pane command %q, want the shell in the foreground", cmd)
			}
			return "0"
		}},
		{"numeric running a program", func(t *testing.T, b *testtmux.Server) string {
			p := b.NewSession("0", d.alpha, 80, 24)
			// exec: dash (Debian's /bin/sh) keeps `sh -c` as the parent of a
			// plain command, so the pane would still report the shell.
			b.Run("respawn-pane", "-k", "-t", p, "exec sleep 300")
			testtmux.WaitFor(t, 5*time.Second, "sleep to run", func() bool {
				return b.Display("#{pane_current_command}", "-t", p) == "sleep"
			})
			return "0"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := testtmux.Start(t)
			from := tc.setup(t, b)
			b.AttachControl(from)
			restoreOnto(t, b, saved, t.TempDir())
			if !sessionExists(b, from) {
				t.Fatalf("session %q was killed", from)
			}
			if got := clientState(b); len(got) != 1 || got[0][1] != "beta" {
				t.Fatalf("client after restore: %q", got)
			}
		})
	}
}

func TestPlaceholderKeptWhenAnotherClientIsOnIt(t *testing.T) {
	d := makeDirs(t)
	saved := savedWithClient(t, d)
	b := testtmux.Start(t)
	b.NewSession("0", d.alpha, 80, 24)
	b.AttachControl("0")
	b.AttachControl("0")
	restoreOnto(t, b, saved, t.TempDir())
	if !sessionExists(b, "0") {
		t.Fatal("session 0 killed while another client was attached to it")
	}
}

func TestProcessRestoreCommandsAreTyped(t *testing.T) {
	dir := testtmux.TempDir(t)
	out := filepath.Join(dir, "argv.txt")
	stub := filepath.Join(dir, "fake prog")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s|' \"$a\"; done > '" + out + "'\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	a := testtmux.Start(t)
	a.NewSession("p", dir, 80, 24)
	det := detectFunc(func(procs.Pane) *snapshot.Restore {
		return &snapshot.Restore{Kind: snapshot.KindCommand, Argv: []string{stub, "two words", "it's", "$HOME"}}
	})
	saved := saveTo(t, a, t.TempDir(), det)
	if r := saved.Sessions[0].Windows[0].Panes[0].Restore; r == nil || r.Argv[0] != stub {
		t.Fatalf("detector result not saved: %+v", r)
	}
	a.Kill()

	b := testtmux.Start(t)
	restoreOnto(t, b, saved, t.TempDir())
	testtmux.WaitFor(t, 5*time.Second, "stub to run", func() bool {
		got, err := os.ReadFile(out)
		return err == nil && string(got) == "two words|it's|$HOME|"
	})
}

func TestCorruptLayoutIsAWarning(t *testing.T) {
	a := testtmux.Start(t)
	dir := testtmux.TempDir(t)
	p := a.NewSession("x", dir, 80, 24)
	a.Split(p, dir, true)
	saved := saveTo(t, a, t.TempDir(), nil)
	a.Kill()
	saved.Sessions[0].Windows[0].Layout = "garbage"

	b := testtmux.Start(t)
	res := restoreOnto(t, b, saved, t.TempDir())
	if len(res.Created) != 1 || len(res.Warnings) == 0 {
		t.Fatalf("want session created with warnings: %+v", res)
	}
	if n := b.Display("#{window_panes}", "-t", "=x:0"); n != "2" {
		t.Errorf("panes = %s, want 2", n)
	}
}
