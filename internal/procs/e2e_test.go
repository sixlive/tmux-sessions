package procs_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sixlive/tmux-sessions/internal/config"
	"github.com/sixlive/tmux-sessions/internal/restore"
	"github.com/sixlive/tmux-sessions/internal/save"
	"github.com/sixlive/tmux-sessions/internal/snapshot"
	"github.com/sixlive/tmux-sessions/internal/testtmux"
)

func writeExe(t *testing.T, path, body string) {
	t.Helper()
	writeScript(t, path, "/bin/sh", body)
}

func writeScript(t *testing.T, path, interpreter, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!"+interpreter+"\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func readFile(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

// roundTrip starts the pane running `run`, waits for ready, saves with cfg,
// restarts the server and restores the snapshot. It returns the snapshot.
func roundTrip(t *testing.T, s *testtmux.Server, bin, dir, run string, ready func() bool, cfg config.Config) *snapshot.Snapshot {
	t.Helper()
	withPath(s, bin)
	pane := s.NewSession("main", dir, 120, 30)
	s.WaitForPaneCwd(pane, dir)
	s.Run("send-keys", "-t", pane, "-l", run)
	s.Run("send-keys", "-t", pane, "Enter")
	testtmux.WaitFor(t, 5*time.Second, "stub to start", ready)

	cfg.Dir = filepath.Join(dir, "snaps")
	res, err := save.Save(t.Context(), save.Options{Client: s.Client, Store: &snapshot.Store{Dir: cfg.Dir}, Config: cfg})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	s.Restart()
	withPath(s, bin)
	if _, err := restore.Restore(t.Context(), res.Snapshot, restore.Options{Client: s.Client, Home: dir}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	return res.Snapshot
}

func baseConfig(dir string) config.Config {
	return config.Default(config.Env{Getenv: func(string) string { return "" }, Home: dir})
}

func TestClaudeResumeEndToEnd(t *testing.T) {
	testtmux.Require(t)
	s := testtmux.Start(t)
	dir := testtmux.TempDir(t)
	bin, sessions := filepath.Join(dir, "bin"), filepath.Join(dir, "sessions")
	for _, d := range []string{bin, sessions} {
		os.MkdirAll(d, 0o755)
	}
	pidFile, argvFile := filepath.Join(dir, "pid"), filepath.Join(dir, "argv")
	// The running "claude": records its pid, then stays alive as a process
	// whose argv[0] is "claude", like Claude Code.
	writeScript(t, filepath.Join(bin, "fakeclaude"), "/bin/bash",
		fmt.Sprintf("echo $$ > %q.tmp && mv %q.tmp %q\nexec -a claude sleep 60\n", pidFile, pidFile, pidFile))
	// The relaunch target.
	writeExe(t, filepath.Join(bin, "claude"), fmt.Sprintf("echo \"$@\" >> %q\nexec sleep 60\n", argvFile))

	cfg := baseConfig(dir)
	cfg.Claude = config.Claude{Enabled: true, SessionsDir: sessions, ExtraArgs: []string{"--model", "x"}}

	var pid string
	snap := roundTrip(t, s, bin, dir, "fakeclaude", func() bool {
		pid = strings.TrimSpace(readFile(pidFile))
		if _, err := strconv.Atoi(pid); err != nil {
			return false
		}
		// Claude Code writes <pid>.json once it is up.
		body := fmt.Sprintf(`{"pid":%s,"sessionId":"abc","cwd":%q}`, pid, dir)
		return os.WriteFile(filepath.Join(sessions, pid+".json"), []byte(body), 0o600) == nil
	}, cfg)

	r := snap.Sessions[0].Windows[0].Panes[0].Restore
	if r == nil || r.Kind != snapshot.KindClaude || r.SessionID != "abc" {
		t.Fatalf("snapshot restore = %+v", r)
	}
	testtmux.WaitFor(t, 5*time.Second, "restored claude to run", func() bool {
		return strings.Contains(readFile(argvFile), "--resume abc --model x")
	})
}

func TestAllowlistedCommandEndToEnd(t *testing.T) {
	testtmux.Require(t)
	s := testtmux.Start(t)
	dir := testtmux.TempDir(t)
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	log := filepath.Join(dir, "log")
	// Appends its args, then blocks in the shell builtin read (no child).
	// It runs as `/bin/sh /path/to/mycmd one two`, so it only matches the
	// allowlist through its interpreter-stripped form.
	writeExe(t, filepath.Join(bin, "mycmd"), fmt.Sprintf("echo \"$@\" >> %q\nread x\n", log))

	cfg := baseConfig(dir)
	cfg.Commands = config.Commands{Enabled: true, Allow: []string{"mycmd *"}}

	snap := roundTrip(t, s, bin, dir, "mycmd one 'two'", func() bool {
		return strings.Count(readFile(log), "\n") >= 1
	}, cfg)

	r := snap.Sessions[0].Windows[0].Panes[0].Restore
	if r == nil || r.Kind != snapshot.KindCommand || !slices.Equal(r.Argv, []string{"mycmd", "one", "two"}) {
		t.Fatalf("snapshot restore = %+v", r)
	}
	testtmux.WaitFor(t, 5*time.Second, "restored command to run again", func() bool {
		return strings.Count(readFile(log), "one two\n") >= 2
	})
}

func TestNothingEnabledRestoresPlainShell(t *testing.T) {
	testtmux.Require(t)
	s := testtmux.Start(t)
	dir := testtmux.TempDir(t)
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	writeExe(t, filepath.Join(bin, "mycmd"), "read x\n")
	snap := roundTrip(t, s, bin, dir, "mycmd", func() bool {
		out := s.Display("#{pane_current_command}")
		return out != ""
	}, baseConfig(dir))
	if r := snap.Sessions[0].Windows[0].Panes[0].Restore; r != nil {
		t.Fatalf("restore = %+v, want nil", r)
	}
}

// withPath makes panes start a plain, non-login /bin/sh with bin first on
// PATH. (A login shell would let macOS path_helper rewrite PATH.)
func withPath(s *testtmux.Server, bin string) {
	s.Run("set-option", "-g", "default-command", "exec env PATH="+bin+":"+os.Getenv("PATH")+" /bin/sh")
}
