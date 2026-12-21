// Package save captures the state of a tmux server into a snapshot and
// stores it, refusing to publish a snapshot that could be wrong.
package save

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sixlive/tmux-sessions/internal/config"
	"github.com/sixlive/tmux-sessions/internal/procs"
	"github.com/sixlive/tmux-sessions/internal/snapshot"
	"github.com/sixlive/tmux-sessions/internal/tmux"
)

// Guard errors: the save was discarded on purpose.
var (
	ErrNoSessions    = errors.New("no sessions to save")
	ErrServerChanged = errors.New("tmux server changed during save")
)

// Options configures Save.
type Options struct {
	Client *tmux.Client
	Store  *snapshot.Store
	Config config.Config
	// Detector overrides procs.NewDetector(Config); tests use it.
	Detector procs.Detector
	Now      func() time.Time
	// Log receives warnings as they happen; nil discards them.
	Log io.Writer
}

// Result describes a save.
type Result struct {
	Snapshot *snapshot.Snapshot
	Path     string // file written, or the unchanged newest one
	Written  bool   // false when content equalled the last snapshot
	Pruned   []string
	// Warnings name what the save had to leave out, such as a pane whose
	// record could not be parsed.
	Warnings []string
}

// Save captures the server, applies the save guards and writes the snapshot,
// then prunes old snapshots.
func Save(ctx context.Context, opts Options) (Result, error) {
	det := opts.Detector
	if det == nil {
		var err error
		if det, err = procs.NewDetector(ctx, opts.Config); err != nil {
			return Result{}, fmt.Errorf("process detection: %w", err)
		}
	}
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}
	log := opts.Log
	if log == nil {
		log = io.Discard
	}
	snap, warnings, err := Capture(ctx, opts.Client, det, now())
	for _, w := range warnings {
		fmt.Fprintf(log, "warning: %s\n", w)
	}
	res := Result{Snapshot: snap, Warnings: warnings}
	if err != nil {
		return res, err
	}
	if len(snap.Sessions) == 0 {
		return res, ErrNoSessions
	}
	wr, err := opts.Store.Write(snap)
	if err != nil {
		return res, err
	}
	res.Path, res.Written = wr.Path, wr.Written
	if wr.Written {
		res.Pruned, err = opts.Store.Prune(opts.Config.KeepDays, opts.Config.KeepMin)
		if err != nil {
			return res, fmt.Errorf("saved, but pruning failed: %w", err)
		}
	}
	return res, nil
}

// serverIdentity reads the server identity a snapshot records, and the
// tmux version.
func serverIdentity(ctx context.Context, c *tmux.Client) (snapshot.Server, string, error) {
	info, err := c.Server(ctx)
	if err != nil {
		return snapshot.Server{}, "", err
	}
	return snapshot.Server{PID: info.PID, StartTime: info.StartTime, SocketPath: info.SocketPath}, info.Version, nil
}

// Capture reads the whole server state. Every query must come from the same
// server: the server identity is read before and after, and a change means
// ErrServerChanged. Pane records that cannot be parsed are left out and
// described in the returned warnings.
func Capture(ctx context.Context, c *tmux.Client, det procs.Detector, now time.Time) (*snapshot.Snapshot, []string, error) {
	before, version, err := serverIdentity(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	sessions, warnings, err := captureSessions(ctx, c, det)
	if err != nil {
		return nil, warnings, err
	}
	snap := &snapshot.Snapshot{
		Version:     snapshot.Version,
		SavedAt:     now.UTC().Truncate(time.Second),
		TmuxVersion: version,
		Server:      before,
		Sessions:    sessions,
	}
	if len(sessions) == 0 {
		// Nothing to publish (guard 1), and list-clients fails on an empty
		// server anyway.
		return snap, warnings, nil
	}
	if snap.Client, err = captureClient(ctx, c); err != nil {
		return nil, warnings, err
	}
	after, _, err := serverIdentity(ctx, c)
	if err != nil {
		return nil, warnings, err
	}
	if after != before {
		return nil, warnings, fmt.Errorf("%w: pid %d -> %d", ErrServerChanged, before.PID, after.PID)
	}
	return snap, warnings, nil
}

// paneFields is everything a snapshot holds about sessions, windows and
// panes. It is read in one list-panes query, so a window or session created
// or killed mid-save cannot leave a half-described entry. The f* constants
// name the positions.
var paneFields = []string{
	"#{session_id}", "#{session_name}", "#{session_path}",
	"#{window_id}", "#{window_index}", "#{window_name}", "#{automatic-rename}", "#{window_layout}",
	"#{window_active}", "#{window_zoomed_flag}", "#{window_last_flag}",
	"#{pane_index}", "#{pane_title}", "#{pane_current_path}", "#{pane_active}",
	"#{pane_current_command}", "#{pane_pid}",
}

const (
	fSessionID = iota
	fSessionName
	fSessionPath
	fWindowID
	fWindowIndex
	fWindowName
	fAutoRename
	fLayout
	fWindowActive
	fZoomed
	fWindowLast
	fPaneIndex
	fPaneTitle
	fPaneCWD
	fPaneActive
	fPaneCommand
	fPanePID
)

// captureSessions builds sessions from the pane records, which tmux lists
// grouped by session and window in index order.
func captureSessions(ctx context.Context, c *tmux.Client, det procs.Detector) ([]snapshot.Session, []string, error) {
	recs, malformed, err := c.QueryPartial(ctx, paneFields, "list-panes", "-a")
	if err != nil {
		// list-panes -a fails with "no current target" on a server without
		// sessions; that is an empty capture, not an error.
		if n, nerr := c.Display(ctx, "#{server_sessions}"); nerr == nil && n == "0" {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	var warnings []string
	recs = slices.DeleteFunc(recs, func(r []string) bool {
		if wellFormed(r) {
			return false
		}
		malformed = append(malformed, strings.Join(r, tmux.Sep))
		return true
	})
	for _, line := range malformed {
		warnings = append(warnings, describeMalformed(line))
	}

	var sessions []snapshot.Session
	sessionAt := map[string]int{} // session id -> position in sessions
	windowAt := map[string]int{}  // session id + window id -> position in the session's windows
	for _, r := range recs {
		si, ok := sessionAt[r[fSessionID]]
		if !ok {
			si = len(sessions)
			sessionAt[r[fSessionID]] = si
			sessions = append(sessions, snapshot.Session{Name: r[fSessionName], Path: r[fSessionPath]})
		}
		sess := &sessions[si]

		// A window linked into several sessions is listed once per session.
		key := r[fSessionID] + r[fWindowID]
		wi, ok := windowAt[key]
		if !ok {
			w, last, err := parseWindow(r)
			if err != nil {
				return nil, warnings, err
			}
			wi = len(sess.Windows)
			windowAt[key] = wi
			sess.Windows = append(sess.Windows, w)
			if w.Active {
				sess.ActiveWindow = w.Index
			}
			if last {
				idx := w.Index
				sess.LastWindow = &idx
			}
		}
		win := &sess.Windows[wi]

		p, pid, err := parsePane(r)
		if err != nil {
			return nil, warnings, err
		}
		target := fmt.Sprintf("%s:%d.%d", sess.Name, win.Index, p.Index)
		p.Restore = det.Detect(procs.Pane{PID: pid, CWD: p.CWD, Target: target})
		win.Panes = append(win.Panes, p)
	}
	return sessions, warnings, nil
}

// describeMalformed names what is known of a record with the wrong field
// count. A newline inside a value splits one record into several lines;
// only the first starts with the session (and maybe the window), the rest
// are pieces of values.
func describeMalformed(line string) string {
	f := strings.Split(line, tmux.Sep)
	if len(f) <= fSessionName || !strings.HasPrefix(f[fSessionID], "$") {
		return fmt.Sprintf("skipped a piece of a broken pane record: %q", line)
	}
	where := fmt.Sprintf("session %q", f[fSessionName])
	if len(f) > fWindowIndex && strings.HasPrefix(f[fWindowID], "@") {
		where += " window " + f[fWindowIndex]
	}
	return fmt.Sprintf("a pane in %s not saved: its record has %d of %d fields (a newline in a name or directory?)",
		where, len(f), len(paneFields))
}

// wellFormed reports whether a record with the right field count really
// is one, not pieces of broken records that happen to add up.
func wellFormed(r []string) bool {
	return strings.HasPrefix(r[fSessionID], "$") && strings.HasPrefix(r[fWindowID], "@")
}

func parseWindow(r []string) (w snapshot.Window, last bool, err error) {
	if w.Index, err = strconv.Atoi(r[fWindowIndex]); err != nil {
		return w, false, fmt.Errorf("window %s index %q: %w", r[fWindowID], r[fWindowIndex], err)
	}
	w.Name, w.Layout = r[fWindowName], r[fLayout]
	flags := []struct {
		dst  *bool
		v    string
		name string
	}{
		{&w.AutomaticRename, r[fAutoRename], "automatic-rename"},
		{&w.Active, r[fWindowActive], "window_active"},
		{&w.Zoomed, r[fZoomed], "window_zoomed_flag"},
		{&last, r[fWindowLast], "window_last_flag"},
	}
	for _, f := range flags {
		if *f.dst, err = tmux.ParseFlag(f.v); err != nil {
			return w, false, fmt.Errorf("window %s %s: %w", r[fWindowID], f.name, err)
		}
	}
	return w, last, nil
}

func parsePane(r []string) (p snapshot.Pane, pid int, err error) {
	if p.Index, err = strconv.Atoi(r[fPaneIndex]); err != nil {
		return p, 0, fmt.Errorf("pane index %q: %w", r[fPaneIndex], err)
	}
	p.Title, p.CWD, p.Command = r[fPaneTitle], r[fPaneCWD], r[fPaneCommand]
	if p.Active, err = tmux.ParseFlag(r[fPaneActive]); err != nil {
		return p, 0, fmt.Errorf("pane_active: %w", err)
	}
	if r[fPanePID] != "" {
		if pid, err = strconv.Atoi(r[fPanePID]); err != nil {
			return p, 0, fmt.Errorf("pane_pid %q: %w", r[fPanePID], err)
		}
	}
	return p, pid, nil
}

// captureClient records the most recently active client's session, or nil
// when no client is attached.
func captureClient(ctx context.Context, c *tmux.Client) (*snapshot.Client, error) {
	ac, err := c.ActiveClient(ctx)
	if err != nil || ac == nil {
		return nil, err
	}
	return &snapshot.Client{Session: ac.Session, LastSession: ac.LastSession}, nil
}
