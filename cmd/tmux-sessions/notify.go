package main

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/sixlive/tmux-sessions/internal/tmux"
)

// How long status-line messages stay up; a key press dismisses them sooner.
// tmux's own default (display-time, 750ms) is too short to read a sentence.
const (
	notifyDone    = 1500 * time.Millisecond
	notifyProblem = 5 * time.Second
	// notifyProgress only bounds a message that the outcome replaces.
	notifyProgress = 30 * time.Second
)

// notifyMsg shows msg in the status line when --notify was given. Failure to
// notify is not worth failing the command over. It reports whether tmux took
// the message.
func (e *env) notifyMsg(ctx context.Context, c *tmux.Client, d time.Duration, msg string) bool {
	if !e.notify {
		return false
	}
	ms := strconv.FormatInt(d.Milliseconds(), 10)
	if _, err := c.Run(ctx, "display-message", "-d", ms, tmux.EscapeFormat(msg)); err != nil {
		e.warnf("notify: %v", err)
		return false
	}
	return true
}

// notifyFailure shows err in the status line and reports whether someone was
// there to see it. The caller then exits 0, because run-shell answers any
// other status with a view-mode screen over the active pane that says only
// "returned 1".
func (e *env) notifyFailure(ctx context.Context, command string, err error) bool {
	if !e.notify {
		return false
	}
	c := e.client()
	if !e.notifyMsg(ctx, c, notifyProblem, fmt.Sprintf("✗ tmux-sessions %s: %v", command, err)) {
		return false
	}
	client, err := c.ActiveClient(ctx)
	return err == nil && client != nil
}
