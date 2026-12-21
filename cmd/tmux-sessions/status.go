package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"time"

	"github.com/sixlive/tmux-sessions/internal/restore"
	"github.com/sixlive/tmux-sessions/internal/snapshot"
	"github.com/sixlive/tmux-sessions/internal/tmux"
)

func runStatus(ctx context.Context, e *env, args []string) error {
	if err := noArgs("status", args); err != nil {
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

	e.printf("server:        %s\n", c.Describe())
	srv, err := c.Server(ctx)
	switch {
	case err == nil:
		e.printf("  pid:         %d (tmux %s, started %s)\n", srv.PID, srv.Version, time.Unix(srv.StartTime, 0).Format(time.RFC3339))
		restored, err := c.ServerOption(ctx, restore.RestoredOption)
		if err != nil {
			return err
		}
		e.printf("  restored:    %s\n", onOff(restored == "1", "yes", "no"))
	case tmux.IsNoServer(err):
		e.printf("  pid:         not running\n")
	default:
		return err
	}
	e.printf("auto_save:     %s (every %s)\n", onOff(cfg.AutoSave, "on", "off"), cfg.SaveInterval)
	e.printf("auto_restore:  %s\n", onOff(cfg.AutoRestore, "on", "off"))
	e.printf("daemon:        %s\n", describeDaemon(ctx, c, cfg.Dir))

	last := "never"
	if snap, err := snapshot.ReadFile(st.LastPath()); err == nil {
		last = snap.SavedAt.Local().Format(time.RFC3339)
	}
	e.printf("last save:     %s\n", last)
	e.printf("save dir:      %s\n", cfg.Dir)
	cfgFile := e.configFile()
	if _, err := os.Stat(cfgFile); errors.Is(err, fs.ErrNotExist) {
		cfgFile += " (not found; using defaults)"
	}
	e.printf("config:        %s\n", cfgFile)
	return nil
}

func onOff(b bool, yes, no string) string {
	if b {
		return yes
	}
	return no
}
