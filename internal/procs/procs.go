// Package procs decides, at save time, which program to relaunch in each
// pane, and turns that decision into the command line restore types into
// the pane's shell.
//
// The seam is small on purpose:
//
//   - save calls NewDetector once per save (it reads the process table
//     there), then Detect once per pane;
//   - the returned *snapshot.Restore is stored verbatim as the pane's
//     "restore" field (nil means a plain shell);
//   - restore calls Command on it and sends the result with `send-keys -l`
//     followed by Enter.
//
// Strategies (claude, nvim, command; see docs/spec.md "Processes") live in
// this package and are chosen inside NewDetector from the config.
package procs

import (
	"context"
	"errors"
	"strings"

	"github.com/sixlive/tmux-sessions/internal/config"
	"github.com/sixlive/tmux-sessions/internal/snapshot"
)

// Pane is what a Detector knows about one pane at save time.
type Pane struct {
	PID    int    // #{pane_pid}, usually the pane's shell
	CWD    string // #{pane_current_path}
	Target string // "session:window.pane", for log messages
}

// Detector finds the program to restore in a pane. It returns nil for a
// plain shell or when nothing matches.
type Detector interface {
	Detect(p Pane) *snapshot.Restore
}

// NewDetector builds the detector for one save from the config.
//
// With every strategy disabled it returns Noop and does not run ps.
func NewDetector(ctx context.Context, cfg config.Config) (Detector, error) {
	return newDetector(cfg, func() (string, error) { return runPS(ctx) })
}

// Noop restores nothing; every pane comes back as a plain shell.
type Noop struct{}

// Detect implements Detector.
func (Noop) Detect(Pane) *snapshot.Restore { return nil }

// Command returns the shell command line for r: its argv, each word quoted
// for a POSIX-compatible shell, joined with spaces.
func Command(r *snapshot.Restore) (string, error) {
	if r == nil || len(r.Argv) == 0 {
		return "", errors.New("restore has no argv")
	}
	words := make([]string, len(r.Argv))
	for i, a := range r.Argv {
		words[i] = ShellQuote(a)
	}
	return strings.Join(words, " "), nil
}

// ShellQuote quotes s for sh, bash, zsh and fish. Words made only of safe
// characters are left bare so the command line reads naturally.
func ShellQuote(s string) string {
	if s != "" && strings.Trim(s, safeChars) == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

const safeChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789@%+=:,./-_"
