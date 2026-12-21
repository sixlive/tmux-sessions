package main

import (
	"context"
	"errors"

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
		e.notifyf(ctx, c, "nothing to save")
		return errors.New("nothing to save: the server has no sessions")
	}
	if err != nil {
		e.notifyf(ctx, c, "save failed: %v", err)
		return err
	}
	snap := res.Snapshot
	if res.Written {
		e.printf("saved %d sessions, %d panes to %s\n", len(snap.Sessions), snap.PaneCount(), res.Path)
		e.notifyf(ctx, c, "saved %s", plural(len(snap.Sessions), "session"))
	} else {
		e.printf("unchanged since %s\n", res.Path)
		e.notifyf(ctx, c, "saved (unchanged)")
	}
	return nil
}
