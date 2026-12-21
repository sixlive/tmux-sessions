package procs

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/sixlive/tmux-sessions/internal/snapshot"
)

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"nvim":            "nvim",
		"--resume":        "--resume",
		"a/b.txt":         "a/b.txt",
		"":                "''",
		"two words":       "'two words'",
		"it's":            `'it'\''s'`,
		"$HOME":           "'$HOME'",
		"semi;colon":      "'semi;colon'",
		"glob*":           "'glob*'",
		"user@host:~/dir": "'user@host:~/dir'",
	} {
		if got := ShellQuote(in); got != want {
			t.Errorf("ShellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

// The quoted command must reproduce the original argv when a real shell
// parses it.
func TestCommandRoundTripsThroughShell(t *testing.T) {
	argv := []string{"printf", "%s|", "plain", "two words", "it's", "$HOME", "", "a\"b", "back\\slash", "*"}
	line, err := Command(&snapshot.Restore{Kind: snapshot.KindCommand, Argv: argv})
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("/bin/sh", "-c", line).Output()
	if err != nil {
		t.Fatalf("sh -c %q: %v", line, err)
	}
	want := strings.Join(argv[2:], "|") + "|"
	if string(out) != want {
		t.Fatalf("shell saw %q, want %q", out, want)
	}
}

func TestCommandRejectsEmpty(t *testing.T) {
	if _, err := Command(nil); err == nil {
		t.Error("nil restore: want error")
	}
	if _, err := Command(&snapshot.Restore{Kind: snapshot.KindNvim}); err == nil {
		t.Error("empty argv: want error")
	}
}
