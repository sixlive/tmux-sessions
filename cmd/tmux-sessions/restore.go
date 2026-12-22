package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sixlive/tmux-sessions/internal/restore"
	"github.com/sixlive/tmux-sessions/internal/snapshot"
	"github.com/sixlive/tmux-sessions/internal/tmux"
)

func runRestore(ctx context.Context, e *env, args []string, latest bool) error {
	if len(args) > 1 {
		return usagef("restore takes at most one FILE")
	}
	if len(args) == 1 && latest {
		return usagef("FILE and --latest are mutually exclusive")
	}
	st, err := e.store()
	if err != nil {
		return err
	}
	c := e.client()

	path, snap, err := pickSnapshot(ctx, e, c, st, args, latest)
	if err != nil {
		return err
	}
	if snap == nil {
		e.printf("no snapshot from an earlier tmux server on this socket to restore in %s (use --latest for the newest one)\n", st.Dir)
		e.notifyMsg(ctx, c, notifyDone, "Nothing to restore")
		markRestored(ctx, e, c)
		return nil
	}

	e.notifyMsg(ctx, c, notifyProgress, fmt.Sprintf("Restoring %s…", plural(len(snap.Sessions), "session")))
	res, err := restore.Restore(ctx, snap, restore.Options{Client: c, Log: e.stderr})
	if err != nil {
		return err
	}
	e.printf("restored %d sessions from %s\n", len(res.Created), path)
	if len(res.Skipped) > 0 {
		e.printf("left existing sessions alone: %s\n", strings.Join(res.Skipped, ", "))
	}
	d := notifyDone
	if len(res.Warnings) > 0 {
		d = notifyProblem
	}
	e.notifyMsg(ctx, c, d, restoreSummary(res))
	return nil
}

// restoreSummary is the one-line outcome. It quotes the first warning,
// because run-shell discards stderr, where the full list goes.
func restoreSummary(res restore.Result) string {
	msg := "Restored " + plural(len(res.Created), "session")
	if len(res.Created) == 0 && len(res.Skipped) > 0 {
		msg = "Nothing to restore"
	}
	if len(res.Skipped) > 0 {
		msg += fmt.Sprintf(", %d already open", len(res.Skipped))
	}
	if len(res.Warnings) == 0 {
		return "✓ " + msg
	}
	return fmt.Sprintf("! %s, %s: %s", msg, plural(len(res.Warnings), "warning"), res.Warnings[0])
}

// pickSnapshot returns the snapshot to restore, or nil when none qualifies.
func pickSnapshot(ctx context.Context, e *env, c *tmux.Client, st *snapshot.Store, args []string, latest bool) (string, *snapshot.Snapshot, error) {
	if len(args) == 1 {
		path, err := st.Resolve(args[0])
		if err != nil {
			return "", nil, err
		}
		snap, err := snapshot.ReadFile(path)
		return path, snap, err
	}
	sel, err := restore.Select(ctx, c, st, latest)
	for _, u := range sel.Unreadable {
		e.warnf("skipped %v", u)
	}
	if errors.Is(err, snapshot.ErrNoSnapshot) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	return sel.Path, sel.Snapshot, nil
}

// markRestored sets the restored flag even when there was nothing to do,
// so boot treats this server as handled. Failing to is only a warning.
func markRestored(ctx context.Context, e *env, c *tmux.Client) {
	if err := restore.MarkRestored(ctx, c); err != nil && !tmux.IsNoServer(err) {
		e.warnf("%v", err)
	}
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
