package main

import (
	"context"
	"fmt"
	"time"

	"github.com/sixlive/tmux-sessions/internal/daemon"
	"github.com/sixlive/tmux-sessions/internal/save"
	"github.com/sixlive/tmux-sessions/internal/tmux"
)

// runDaemon runs until its server goes away or ctx is cancelled by
// SIGTERM/SIGINT; either way it exits without a final save.
func runDaemon(ctx context.Context, e *env, args []string) error {
	if err := noArgs("daemon", args); err != nil {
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
	return daemon.Run(ctx, daemon.Options{
		Client:           c,
		Dir:              cfg.Dir,
		SaveInterval:     cfg.SaveInterval.Duration,
		LivenessInterval: livenessOverride(e),
		Log:              e.stderr,
		Save: func(ctx context.Context) (save.Result, error) {
			return save.Save(ctx, save.Options{Client: c, Store: st, Config: cfg})
		},
	})
}

// daemonRunning reports whether a daemon holds the lock for c's server.
func daemonRunning(ctx context.Context, c *tmux.Client, dir string) (pid int, running bool, err error) {
	srv, err := c.Server(ctx)
	if err != nil {
		return 0, false, err
	}
	return daemon.Held(daemon.LockPath(dir, srv.SocketPath, srv.PID))
}

func describeDaemon(ctx context.Context, c *tmux.Client, dir string) string {
	pid, running, err := daemonRunning(ctx, c, dir)
	switch {
	case tmux.IsNoServer(err):
		return "not running (no server)"
	case err != nil:
		return fmt.Sprintf("unknown (%v)", err)
	case running && pid > 0:
		return fmt.Sprintf("running (pid %d)", pid)
	case running:
		return "running"
	}
	return "not running"
}

// livenessEnv shortens the liveness check interval; tests use it, it is not
// a user setting.
const livenessEnv = "TMUX_SESSIONS_LIVENESS_INTERVAL"

func livenessOverride(e *env) time.Duration {
	d, err := time.ParseDuration(e.getenv(livenessEnv))
	if err != nil {
		return 0
	}
	return d
}
