package main

import (
	"context"
	"errors"
	"fmt"
	"text/tabwriter"

	"github.com/sixlive/tmux-sessions/internal/restore"
	"github.com/sixlive/tmux-sessions/internal/snapshot"
	"github.com/sixlive/tmux-sessions/internal/tmux"
)

func runList(ctx context.Context, e *env, args []string) error {
	if err := noArgs("list", args); err != nil {
		return err
	}
	st, err := e.store()
	if err != nil {
		return err
	}
	entries, err := st.List()
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		e.printf("no snapshots in %s\n", st.Dir)
		return nil
	}
	c := e.client()
	current, err := c.Server(ctx)
	running := err == nil
	if err != nil && !tmux.IsNoServer(err) {
		return err
	}
	sel, err := restore.Select(ctx, c, st, false)
	if err != nil && !errors.Is(err, snapshot.ErrNoSnapshot) {
		return err
	}

	tw := tabwriter.NewWriter(e.stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "\tSAVED (UTC)\tSESSIONS\tPANES\tSERVER\tFILE")
	for _, entry := range entries {
		snap, err := snapshot.ReadFile(entry.Path)
		if err != nil {
			fmt.Fprintf(tw, "\t%s\t?\t?\tunreadable\t%s\n", entry.Time.Format("2006-01-02 15:04:05"), entry.Name)
			continue
		}
		mark := ""
		if entry.Path == sel.Path {
			mark = "*"
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\t%s\n", mark, snap.SavedAt.UTC().Format("2006-01-02 15:04:05"),
			len(snap.Sessions), snap.PaneCount(), describeServer(snap.Server, current, running), entry.Name)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	switch {
	case sel.Path != "":
		e.printf("\n* is what `restore` picks: the newest snapshot of an earlier server on this socket\n")
	case !running:
		e.printf("\nno tmux server is running on the %s, so `restore` has nothing to restore into\n", c.Describe())
	default:
		e.printf("\n`restore` has nothing to pick: no snapshot of an earlier server on this socket (--latest takes the newest one on it)\n")
	}
	return nil
}

// describeServer names the server a snapshot came from, relative to the
// running one: only snapshots from the same socket are restore candidates.
func describeServer(saved snapshot.Server, current tmux.ServerInfo, running bool) string {
	s := fmt.Sprintf("pid %d", saved.PID)
	switch {
	case saved.SocketPath == "":
		return s + " (socket unknown)"
	case !running:
		return s + " on " + saved.SocketPath
	case saved.SocketPath != current.SocketPath:
		return s + " (other socket " + saved.SocketPath + ")"
	case saved.PID == current.PID && saved.StartTime == current.StartTime:
		return s + " (current)"
	}
	return s
}
