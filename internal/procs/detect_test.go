package procs

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/sixlive/tmux-sessions/internal/config"
	"github.com/sixlive/tmux-sessions/internal/snapshot"
)

func cfgFor(t *testing.T) config.Config {
	t.Helper()
	c := config.Default(config.Env{Getenv: func(string) string { return "" }, Home: t.TempDir()})
	c.Claude.SessionsDir = t.TempDir()
	return c
}

func detect(t *testing.T, cfg config.Config, ps string, p Pane) *snapshot.Restore {
	t.Helper()
	d, err := newDetector(cfg, func() (string, error) { return ps, nil })
	if err != nil {
		t.Fatal(err)
	}
	return d.Detect(p)
}

// Columns: pid ppid pgid tpgid args. The pane shell 100 runs claude (400)
// in the foreground; nvim (200) and ssh (300) are background jobs.
const tbl = `
  100     1   100   400 -sh
  200   100   200   400 nvim  -S   foo.vim
  300   100   300   400 /usr/bin/ssh   host
  301   300   300   400 ssh-helper
  400   100   400   400 claude
garbage line
12 x 1 1 notanumber
 500 1 500 500
`

func TestParseTable(t *testing.T) {
	tb := parseTable(tbl)
	if got := tb.procs[200].Argv; !slices.Equal(got, []string{"nvim", "-S", "foo.vim"}) {
		t.Errorf("argv 200 = %q", got)
	}
	if p := tb.procs[301]; p.PPID != 300 || p.PGID != 300 || p.TPGID != 400 {
		t.Errorf("row 301 = %+v", p)
	}
	if len(tb.procs) != 5 {
		t.Errorf("parsed %d rows, want 5: %v", len(tb.procs), tb.procs)
	}
	if got := tb.descendants(100); !slices.Equal(got, []int{200, 300, 400, 301}) {
		t.Errorf("descendants = %v", got)
	}
	if fg, ok := tb.foreground(100); !ok || fg.PID != 400 {
		t.Errorf("foreground = %+v, %v; want 400", fg, ok)
	}
	if !tb.HasChildren(100) || tb.HasChildren(400) || tb.HasChildren(999) {
		t.Error("HasChildren wrong")
	}
}

func TestDescendantsCycle(t *testing.T) {
	tb := parseTable("1 2 1 1 a\n2 1 2 1 b\n")
	if got := tb.descendants(1); !slices.Equal(got, []int{2}) {
		t.Errorf("got %v", got)
	}
}

func TestDisabledAndNoForeground(t *testing.T) {
	cfg := cfgFor(t)
	d, err := newDetector(cfg, func() (string, error) { t.Error("ps ran"); return "", nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.(Noop); !ok {
		t.Error("all disabled should be Noop")
	}
	cfg.Nvim.Enabled = true
	if r := detect(t, cfg, tbl, Pane{PID: 999}); r != nil {
		t.Errorf("unknown pane pid: %+v", r)
	}
	cfg.Nvim.Enabled = false
	cfg.Commands.Enabled = true
	cfg.Commands.Allow = []string{"*"}
	if r := detect(t, cfg, tbl, Pane{PID: 200}); r != nil {
		t.Errorf("pid with no children: %+v", r)
	}
}

// Only the terminal's foreground program counts: not background jobs, and
// not the shell itself when it sits at its prompt.
func TestBackgroundJobsAndIdleShellNotMatched(t *testing.T) {
	cfg := cfgFor(t)
	cfg.Nvim.Enabled = true
	cfg.Commands.Enabled = true
	cfg.Commands.Allow = []string{"*"}
	// Shell 10 at its prompt (it is the foreground group) with nvim and
	// sleep stopped or running in the background.
	ps := "10 1 10 10 sh\n11 10 11 10 nvim a.txt\n12 10 12 10 sleep 300\n"
	if r := detect(t, cfg, ps, Pane{PID: 10}); r != nil {
		t.Errorf("background job matched: %+v", r)
	}
	// The same jobs with sleep brought to the foreground.
	ps = "10 1 10 12 sh\n11 10 11 12 nvim a.txt\n12 10 12 12 sleep 300\n"
	r := detect(t, cfg, ps, Pane{PID: 10})
	if want := []string{"sleep", "300"}; r == nil || r.Kind != snapshot.KindCommand || !slices.Equal(r.Argv, want) {
		t.Errorf("foreground sleep: %+v", r)
	}
}

func writeSession(t *testing.T, dir, pid, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, pid+".json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestClaude(t *testing.T) {
	cfg := cfgFor(t)
	cfg.Claude.Enabled = true
	cfg.Claude.ExtraArgs = []string{"--model", "x"}
	pane := Pane{PID: 100}
	want := &snapshot.Restore{Kind: snapshot.KindClaude, Argv: []string{"claude", "--resume", "abc", "--model", "x"}, SessionID: "abc"}

	for _, tt := range []struct {
		name, body string
		want       *snapshot.Restore
	}{
		{"invalid json", `{not json`, nil},
		{"empty id", `{"pid":400,"sessionId":""}`, nil},
		{"no pid field", `{"sessionId":"abc"}`, nil},
		{"stale file for a reused pid", `{"pid":19485,"sessionId":"abc"}`, nil},
		{"matching pid", `{"pid":400,"sessionId":"abc","cwd":"/x","startedAt":1}`, want},
	} {
		t.Run(tt.name, func(t *testing.T) {
			writeSession(t, cfg.Claude.SessionsDir, "400", tt.body)
			if r := detect(t, cfg, tbl, pane); !reflect.DeepEqual(r, tt.want) {
				t.Errorf("got %+v, want %+v", r, tt.want)
			}
		})
	}

	// The file is there and matches, but the process is not claude.
	notClaude := "100 1 100 400 -sh\n400 100 400 400 node server.js\n"
	if r := detect(t, cfg, notClaude, pane); r != nil {
		t.Errorf("non-claude argv[0]: %+v", r)
	}
	// Claude started as the pane's own process (no shell, as hive does) has
	// no descendants but is still restored.
	if r := detect(t, cfg, "400 1 400 400 /usr/local/bin/claude --flag\n", Pane{PID: 400}); !reflect.DeepEqual(r, want) {
		t.Errorf("claude as pane process: got %+v, want %+v", r, want)
	}
	cfg.Claude.Enabled = false
	if r := detect(t, cfg, tbl, pane); r != nil {
		t.Errorf("disabled: %+v", r)
	}
}

func TestClaudeBeatsNvim(t *testing.T) {
	cfg := cfgFor(t)
	cfg.Claude.Enabled, cfg.Nvim.Enabled = true, true
	writeSession(t, cfg.Claude.SessionsDir, "11", `{"pid":11,"sessionId":"abc"}`)
	// nvim in the foreground, claude in the background.
	ps := "10 1 10 12 sh\n11 10 11 12 claude\n12 10 12 12 nvim\n"
	if r := detect(t, cfg, ps, Pane{PID: 10}); r == nil || r.Kind != snapshot.KindClaude {
		t.Errorf("got %+v", r)
	}
}

func TestNvim(t *testing.T) {
	cwd := t.TempDir()
	cfg := cfgFor(t)
	cfg.Nvim.Enabled = true
	cfg.Nvim.Strategy = config.NvimSession
	fg := func(args string) string { return "10 1 10 11 sh\n11 10 11 11 " + args + "\n" }
	ps := fg("/opt/bin/vim a.txt b.txt")

	r := detect(t, cfg, ps, Pane{PID: 10, CWD: cwd})
	if want := []string{"/opt/bin/vim", "a.txt", "b.txt"}; r == nil || !slices.Equal(r.Argv, want) || r.Kind != snapshot.KindNvim {
		t.Errorf("no session file: %+v", r)
	}
	if err := os.WriteFile(filepath.Join(cwd, "Session.vim"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r = detect(t, cfg, ps, Pane{PID: 10, CWD: cwd})
	if r == nil || !slices.Equal(r.Argv, []string{"nvim", "-S"}) {
		t.Errorf("Session.vim: %+v", r)
	}
	// -S in argv is reused as-is.
	r = detect(t, cfg, fg("nvim -S my.vim"), Pane{PID: 10, CWD: cwd})
	if r == nil || !slices.Equal(r.Argv, []string{"nvim", "-S", "my.vim"}) {
		t.Errorf("-S: %+v", r)
	}
	// args strategy ignores Session.vim.
	cfg.Nvim.Strategy = config.NvimArgs
	r = detect(t, cfg, ps, Pane{PID: 10, CWD: cwd})
	if r == nil || len(r.Argv) != 3 {
		t.Errorf("args: %+v", r)
	}
	if r := detect(t, cfg, fg("nvimlike x"), Pane{PID: 10}); r != nil {
		t.Errorf("nvimlike: %+v", r)
	}
	// nvim as the pane's own process is not typed into a new shell.
	if r := detect(t, cfg, "10 1 10 10 nvim\n", Pane{PID: 10}); r != nil {
		t.Errorf("nvim as pane process: %+v", r)
	}
	cfg.Nvim.Enabled = false
	if r := detect(t, cfg, ps, Pane{PID: 10, CWD: cwd}); r != nil {
		t.Errorf("disabled: %+v", r)
	}
}

func TestCommandAllowlist(t *testing.T) {
	cfg := cfgFor(t)
	cfg.Commands.Enabled = true
	cfg.Commands.Allow = []string{"htop", "ssh *", "tail -f /var/log/x", "composer dev", "script x"}
	for _, tt := range []struct {
		args string
		want []string // restore argv; nil means no match
	}{
		{"htop", []string{"htop"}},
		{"/usr/bin/htop", []string{"htop"}},
		{"htop -d 5", nil}, // exact entry
		{"/usr/bin/ssh host", []string{"ssh", "host"}},
		{"ssh", nil}, // the prefix includes the space
		{"sshd host", nil},
		{"tail  -f /var/log/x", []string{"tail", "-f", "/var/log/x"}}, // whitespace-normalised
		{"php /opt/homebrew/bin/composer dev", []string{"composer", "dev"}},
		{"/bin/sh /path/script x", []string{"script", "x"}},
		{"/bin/sh -c script x", nil}, // argv[1] is a flag
		{"/usr/bin/vim script x", nil},
		{"vim x", nil},
	} {
		ps := "10 1 10 11 sh\n11 10 11 11 " + tt.args + "\n"
		r := detect(t, cfg, ps, Pane{PID: 10})
		switch {
		case tt.want == nil && r != nil:
			t.Errorf("%q: got %+v, want no match", tt.args, r)
		case tt.want != nil && (r == nil || r.Kind != snapshot.KindCommand || !slices.Equal(r.Argv, tt.want)):
			t.Errorf("%q: got %+v, want argv %q", tt.args, r, tt.want)
		}
	}
	cfg.Commands.Enabled = false
	if r := detect(t, cfg, "10 1 10 11 sh\n11 10 11 11 htop\n", Pane{PID: 10}); r != nil {
		t.Errorf("disabled: %+v", r)
	}
}

// The program the user started leads the foreground group; its own
// children (same group) are not what gets restored.
func TestCommandUsesForegroundLeader(t *testing.T) {
	cfg := cfgFor(t)
	cfg.Commands.Enabled = true
	cfg.Commands.Allow = []string{"leaf*", "wrapper"}
	r := detect(t, cfg, "10 1 10 11 sh\n11 10 11 11 wrapper\n12 11 11 11 leaf a\n", Pane{PID: 10})
	if r == nil || !slices.Equal(r.Argv, []string{"wrapper"}) {
		t.Errorf("got %+v", r)
	}
}
