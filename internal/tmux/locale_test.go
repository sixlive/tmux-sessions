package tmux_test

import (
	"strings"
	"testing"

	"github.com/sixlive/tmux-sessions/internal/testtmux"
	"github.com/sixlive/tmux-sessions/internal/tmux"
)

// Without a UTF-8 locale the tmux client rewrites control and non-ASCII bytes
// in its output as "_". Queries must still split on \x1f and non-ASCII names
// must survive, as happens when tmux-sessions runs under launchd, cron, LANG=C
// or a stripped environment.
func TestQueriesWorkWithoutUTF8Locale(t *testing.T) {
	s := testtmux.Start(t)
	const name = "café ☕"
	s.NewSession(name, testtmux.TempDir(t), 80, 24)

	var env []string
	for _, kv := range testtmux.Env() {
		if strings.HasPrefix(kv, "LANG=") || strings.HasPrefix(kv, "LC_") {
			continue
		}
		env = append(env, kv)
	}
	c := &tmux.Client{SocketName: s.Client.SocketName, Env: append(env, "LANG=C")}

	info, err := c.Server(t.Context())
	if err != nil {
		t.Fatalf("Server under LANG=C: %v", err)
	}
	if info.PID == 0 || info.Version == "" {
		t.Fatalf("Server under LANG=C: %+v", info)
	}
	out, err := c.Run(t.Context(), "list-sessions", "-F", "#{session_name}")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSuffix(out, "\n"); got != name {
		t.Fatalf("session name under LANG=C = %q, want %q", got, name)
	}
}
