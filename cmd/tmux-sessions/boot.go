package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/sixlive/tmux-sessions/internal/config"
	"github.com/sixlive/tmux-sessions/internal/daemon"
	"github.com/sixlive/tmux-sessions/internal/restore"
	"github.com/sixlive/tmux-sessions/internal/tmux"
)

func runBoot(ctx context.Context, e *env, args []string) error {
	if err := noArgs("boot", args); err != nil {
		return err
	}
	cfg, err := e.config()
	if err != nil {
		return err
	}
	c := e.client()
	srv, err := c.Server(ctx)
	if err != nil {
		return err
	}

	done, err := c.ServerOption(ctx, restore.RestoredOption)
	if err != nil {
		return err
	}
	if done == "" {
		// A failed restore must not stop the daemon or re-run on re-source.
		if err := bootRestore(ctx, e, c, cfg, srv); err != nil {
			e.warnf("boot restore: %v", err)
		}
		markRestored(ctx, e, c)
	}
	if !cfg.AutoSave {
		return nil
	}
	return ensureDaemon(e, c, cfg, srv)
}

// bootRestore restores the previous server's snapshot when this server is
// fresh enough and auto_restore is on.
func bootRestore(ctx context.Context, e *env, c *tmux.Client, cfg config.Config, srv tmux.ServerInfo) error {
	if !cfg.AutoRestore {
		return nil
	}
	if age := time.Since(time.Unix(srv.StartTime, 0)); age > cfg.BootWindow.Duration {
		return nil
	}
	st, err := e.store()
	if err != nil {
		return err
	}
	_, snap, err := pickSnapshot(ctx, e, c, st, nil, false)
	if err != nil || snap == nil {
		return err
	}
	res, err := restore.Restore(ctx, snap, restore.Options{Client: c, Log: e.stderr})
	if err != nil {
		e.notifyf(ctx, c, "restore failed: %v", err)
		return err
	}
	e.notifyf(ctx, c, "restored %s", plural(len(res.Created), "session"))
	return nil
}

// ensureDaemon starts a detached daemon unless one already holds this
// server's lock. The daemon's own lock is the real guard; the check here
// only avoids spawning a process that would exit at once.
func ensureDaemon(e *env, c *tmux.Client, cfg config.Config, srv tmux.ServerInfo) error {
	_, running, err := daemon.Held(daemon.LockPath(cfg.Dir, srv.SocketPath, srv.PID))
	if err != nil || running {
		return err
	}
	return spawnDaemon(e, c, cfg, srv)
}

// spawnDaemon starts `tmux-sessions daemon` in its own session with no
// stdin and its output in the save dir's log. Nothing it inherits can keep
// run-shell's pipes open, because stdout and stderr are replaced and every
// other descriptor is close-on-exec.
func spawnDaemon(e *env, c *tmux.Client, cfg config.Config, srv tmux.ServerInfo) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find own executable: %w", err)
	}
	logf, err := daemon.OpenLog(cfg.Dir)
	if err != nil {
		return err
	}
	defer logf.Close()
	log.New(logf, fmt.Sprintf("tmux-sessions boot[%d]: ", os.Getpid()), log.LstdFlags|log.Lmsgprefix).
		Printf("starting daemon for server pid %d on %s", srv.PID, srv.SocketPath)

	cmd := exec.Command(exe, daemonArgs(e, c, cfg)...)
	cmd.Env = tmux.CleanEnv(os.Environ())
	cmd.Stdin = nil // /dev/null
	cmd.Stdout = logf
	cmd.Stderr = logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start daemon: %w", err)
	}
	return cmd.Process.Release()
}

// daemonArgs repeats the global flags that pick the server, config and dir.
// The socket comes from the resolved client, so a socket taken from $TMUX is
// passed explicitly (the daemon runs without TMUX).
func daemonArgs(e *env, c *tmux.Client, cfg config.Config) []string {
	var args []string
	if c.SocketName != "" {
		args = append(args, "--socket-name", c.SocketName)
	}
	if c.SocketPath != "" {
		args = append(args, "--socket-path", c.SocketPath)
	}
	if e.configPath != "" {
		args = append(args, "--config", e.configPath)
	}
	// Always pass the resolved dir so config and flags cannot disagree.
	args = append(args, "--dir", cfg.Dir)
	return append(args, "daemon")
}
