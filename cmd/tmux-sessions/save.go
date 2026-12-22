package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/sixlive/tmux-sessions/internal/daemon"
	"github.com/sixlive/tmux-sessions/internal/save"
)

func runSave(ctx context.Context, e *env, args []string) error {
	if err := noArgs("save", args); err != nil {
		return err
	}
	cfg, err := e.config()
	if err != nil {
		return err
	}
	st, err := e.store()
	if err != nil {
		return err
	}
	c := e.client()
	res, err := save.Save(ctx, save.Options{Client: c, Store: st, Config: cfg, Log: e.stderr})
	if errors.Is(err, save.ErrNoSessions) {
		return errors.New("nothing to save: the server has no sessions")
	}
	if err != nil {
		return err
	}
	// This save supersedes a failed auto-save the status line may still show.
	if err := daemon.ClearStatus(ctx, c); err != nil {
		e.warnf("%v", err)
	}
	snap := res.Snapshot
	if res.Written {
		e.printf("saved %d sessions, %d panes to %s\n", len(snap.Sessions), snap.PaneCount(), res.Path)
		e.notifyMsg(ctx, c, notifyDone, fmt.Sprintf("✓ Saved %s, %s", plural(len(snap.Sessions), "session"), plural(snap.PaneCount(), "pane")))
	} else {
		e.printf("unchanged since %s\n", res.Path)
		e.notifyMsg(ctx, c, notifyDone, "✓ Already saved, nothing changed")
	}
	return nil
}
