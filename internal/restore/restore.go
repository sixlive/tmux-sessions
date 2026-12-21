// Package restore rebuilds sessions from a snapshot on a tmux server.
package restore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/sixlive/tmux-sessions/internal/procs"
	"github.com/sixlive/tmux-sessions/internal/snapshot"
	"github.com/sixlive/tmux-sessions/internal/tmux"
)

// RestoredOption is set on the server once a restore (or boot) has run.
const RestoredOption = "@tmux-sessions-restored"

// MarkRestored sets RestoredOption on the server, so boot treats it as
// handled even when there was nothing to restore.
func MarkRestored(ctx context.Context, c *tmux.Client) error {
	if err := c.SetServerOption(ctx, RestoredOption, "1"); err != nil {
		return fmt.Errorf("set %s: %w", RestoredOption, err)
	}
	return nil
}

// Options configures Restore.
type Options struct {
	Client *tmux.Client
	// Home is the last-resort directory; defaults to the user's home.
	Home string
	// Log receives warnings and notes as they happen; nil discards them.
	Log io.Writer
}

// Result reports what Restore did.
type Result struct {
	Created  []string // sessions created
	Skipped  []string // sessions that already existed and were left alone
	Warnings []string
}

// restorer is the state of one Restore call; it never outlives the call,
// so it carries the call's ctx.
type restorer struct {
	ctx  context.Context
	c    *tmux.Client
	home string
	log  io.Writer
	res  Result
	// pending process restores, sent once every layout is in place.
	commands []paneCommand
}

type paneCommand struct {
	paneID, label string
	restore       *snapshot.Restore
}

// Restore creates every session in snap that does not exist on the server.
// Per-session and per-pane problems are warnings; only failing to talk to
// the server at all is an error.
func Restore(ctx context.Context, snap *snapshot.Snapshot, opts Options) (Result, error) {
	home := opts.Home
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return Result{}, fmt.Errorf("home directory: %w", err)
		}
	}
	log := opts.Log
	if log == nil {
		log = io.Discard
	}
	r := &restorer{ctx: ctx, c: opts.Client, home: home, log: log}

	existing, err := r.sessionIDs()
	if err != nil {
		return Result{}, err
	}
	for _, sess := range snap.Sessions {
		if _, ok := existing[sess.Name]; ok {
			r.res.Skipped = append(r.res.Skipped, sess.Name)
			r.note("session %q already exists; left alone", sess.Name)
			continue
		}
		if err := r.session(sess); err != nil {
			r.warn("session %q not restored: %v", sess.Name, err)
			continue
		}
		r.res.Created = append(r.res.Created, sess.Name)
	}
	r.sendCommands()
	if snap.Client != nil {
		r.switchClient(snap)
	}
	if err := MarkRestored(ctx, r.c); err != nil {
		if !tmux.IsNoServer(err) {
			return r.res, err
		}
		r.warn("no tmux server running; nothing restored")
	}
	return r.res, nil
}

func (r *restorer) warn(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	r.res.Warnings = append(r.res.Warnings, msg)
	fmt.Fprintf(r.log, "warning: %s\n", msg)
}

func (r *restorer) note(format string, args ...any) {
	fmt.Fprintf(r.log, format+"\n", args...)
}

// run runs one tmux command on the target server.
func (r *restorer) run(args ...string) (string, error) {
	return r.c.Run(r.ctx, args...)
}

// sessionIDs maps session names to ids; empty when no server runs.
func (r *restorer) sessionIDs() (map[string]string, error) {
	recs, err := r.c.Query(r.ctx, []string{"#{session_name}", "#{session_id}"}, "list-sessions")
	if err != nil {
		if tmux.IsNoServer(err) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	ids := make(map[string]string, len(recs))
	for _, rec := range recs {
		ids[rec[0]] = rec[1]
	}
	return ids, nil
}

func isDir(path string) bool {
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

func describe(path string) string {
	if path == "" {
		return "(empty)"
	}
	return path
}

// sessionDir is the session's saved path, or home when it is gone.
func (r *restorer) sessionDir(sess snapshot.Session) string {
	if isDir(sess.Path) {
		return sess.Path
	}
	r.warn("%s: session directory %s missing; using %s", sess.Name, describe(sess.Path), r.home)
	return r.home
}

// paneDir is the pane's saved cwd, falling back to the session path and then
// home, with a warning naming the pane.
func (r *restorer) paneDir(sess snapshot.Session, label string, p snapshot.Pane) string {
	if isDir(p.CWD) {
		return p.CWD
	}
	fallback := r.home
	if isDir(sess.Path) {
		fallback = sess.Path
	}
	r.warn("%s: directory %s missing; using %s", label, describe(p.CWD), fallback)
	return fallback
}

type createdWindow struct {
	saved   snapshot.Window
	id      string
	paneIDs []string
}

func (r *restorer) session(sess snapshot.Session) error {
	if len(sess.Windows) == 0 {
		return errors.New("no windows in snapshot")
	}
	w, h, err := tmux.LayoutSize(sess.Windows[0].Layout)
	if err != nil {
		w, h = 80, 24
		r.warn("%s: %v; using %dx%d", sess.Name, err, w, h)
	}
	// The session starts with a placeholder window in the session path, so
	// the session's own directory round-trips. Saved windows are created at
	// their indexes with new-window -k, which replaces the placeholder when
	// it sits on a saved index; otherwise it is killed afterwards.
	ids, err := r.c.RunRecord(r.ctx, []string{"#{session_id}", "#{window_id}", "#{window_index}"},
		"new-session", "-d", "-s", tmux.EscapeFormat(sess.Name),
		"-c", tmux.EscapeFormat(r.sessionDir(sess)),
		"-x", strconv.Itoa(w), "-y", strconv.Itoa(h))
	if err != nil {
		return err
	}
	sid, placeholder := ids[0], ids[1]
	placeholderIndex, err := strconv.Atoi(ids[2])
	if err != nil {
		return fmt.Errorf("new-session window index %q: %w", ids[2], err)
	}
	// With renumber-windows on, killing the placeholder (or replacing it with
	// new-window -k) would shift the saved indexes. Turn it off for this
	// session while building it; unsetting it afterwards hands the session
	// back to the global setting, which applies from the next window close.
	if _, err := r.run("set-option", "-t", sid, "renumber-windows", "off"); err != nil {
		r.warn("%s: renumber-windows not suspended; window indexes may shift: %v", sess.Name, err)
	}

	var windows []createdWindow
	placeholderReplaced := false
	for _, win := range sess.Windows {
		cw, err := r.window(sess, sid, win)
		if err != nil {
			r.warn("%s:%d: window not restored: %v", sess.Name, win.Index, err)
			continue
		}
		windows = append(windows, cw)
		if win.Index == placeholderIndex {
			placeholderReplaced = true
		}
	}
	if len(windows) == 0 {
		_, _ = r.run("kill-session", "-t", sid)
		return errors.New("no window could be created")
	}
	if !placeholderReplaced {
		if _, err := r.run("kill-window", "-t", placeholder); err != nil {
			r.warn("%s: removing placeholder window: %v", sess.Name, err)
		}
	}
	if _, err := r.run("set-option", "-u", "-t", sid, "renumber-windows"); err != nil {
		r.warn("%s: renumber-windows left off for this session: %v", sess.Name, err)
	}
	for _, cw := range windows {
		r.arrange(sess, cw)
	}
	r.selectWindows(sess, windows)
	return nil
}

func (r *restorer) window(sess snapshot.Session, sid string, win snapshot.Window) (createdWindow, error) {
	cw := createdWindow{saved: win}
	if len(win.Panes) == 0 {
		return cw, errors.New("no panes in snapshot")
	}
	label := func(i int) string { return fmt.Sprintf("%s:%d.%d", sess.Name, win.Index, win.Panes[i].Index) }

	args := []string{"new-window", "-d", "-k", "-t", fmt.Sprintf("%s:%d", sid, win.Index),
		"-c", tmux.EscapeFormat(r.paneDir(sess, label(0), win.Panes[0]))}
	if !win.AutomaticRename {
		args = append(args, "-n", tmux.EscapeFormat(win.Name))
	}
	ids, err := r.c.RunRecord(r.ctx, []string{"#{window_id}", "#{pane_id}"}, args...)
	if err != nil {
		return cw, err
	}
	cw.id = ids[0]
	cw.paneIDs = []string{ids[1]}

	for i := 1; i < len(win.Panes); i++ {
		id, err := r.split(cw, r.paneDir(sess, label(i), win.Panes[i]))
		if err != nil {
			r.warn("%s: pane not restored: %v", label(i), err)
			break
		}
		cw.paneIDs = append(cw.paneIDs, id)
	}
	return cw, nil
}

// split appends a pane after the last one, so pane order matches the saved
// order that select-layout assigns cells by. When the window is too cramped
// to split, it is tiled first; the saved layout is applied afterwards anyway.
func (r *restorer) split(cw createdWindow, dir string) (string, error) {
	fields := []string{"#{pane_id}"}
	args := []string{"split-window", "-d", "-t", cw.paneIDs[len(cw.paneIDs)-1], "-c", tmux.EscapeFormat(dir)}
	rec, err := r.c.RunRecord(r.ctx, fields, args...)
	if err != nil {
		if _, terr := r.run("select-layout", "-t", cw.id, "tiled"); terr != nil {
			return "", err
		}
		if rec, err = r.c.RunRecord(r.ctx, fields, args...); err != nil {
			return "", err
		}
	}
	return rec[0], nil
}

// arrange applies layout, titles, name, active pane and zoom to one window.
func (r *restorer) arrange(sess snapshot.Session, cw createdWindow) {
	win := cw.saved
	where := fmt.Sprintf("%s:%d", sess.Name, win.Index)
	if len(cw.paneIDs) == len(win.Panes) {
		if _, err := r.run("select-layout", "-t", cw.id, win.Layout); err != nil {
			r.warn("%s: layout not applied: %v", where, err)
		}
	} else {
		r.warn("%s: %d of %d panes restored; saved layout not applied", where, len(cw.paneIDs), len(win.Panes))
	}

	active := ""
	for i, id := range cw.paneIDs {
		p := win.Panes[i]
		if _, err := r.run("select-pane", "-t", id, "-T", tmux.EscapeFormat(p.Title)); err != nil {
			r.warn("%s.%d: title not set: %v", where, p.Index, err)
		}
		if p.Active {
			active = id
		}
		if p.Restore != nil {
			r.commands = append(r.commands, paneCommand{paneID: id, label: fmt.Sprintf("%s.%d", where, p.Index), restore: p.Restore})
		}
	}

	if !win.AutomaticRename {
		if _, err := r.run("set-option", "-w", "-t", cw.id, "automatic-rename", "off"); err != nil {
			r.warn("%s: automatic-rename not turned off: %v", where, err)
		}
	}
	if active != "" {
		if _, err := r.run("select-pane", "-t", active); err != nil {
			r.warn("%s: active pane not selected: %v", where, err)
		}
		if win.Zoomed && len(cw.paneIDs) > 1 {
			if _, err := r.run("resize-pane", "-Z", "-t", active); err != nil {
				r.warn("%s: zoom not restored: %v", where, err)
			}
		}
	}
}

// selectWindows makes the saved last window the alternate window by
// selecting it before the active one.
func (r *restorer) selectWindows(sess snapshot.Session, windows []createdWindow) {
	byIndex := map[int]string{}
	for _, cw := range windows {
		byIndex[cw.saved.Index] = cw.id
	}
	if sess.LastWindow != nil {
		if id, ok := byIndex[*sess.LastWindow]; ok {
			if _, err := r.run("select-window", "-t", id); err != nil {
				r.warn("%s: last window not restored: %v", sess.Name, err)
			}
		}
	}
	id, ok := byIndex[sess.ActiveWindow]
	if !ok {
		r.warn("%s: active window %d was not restored", sess.Name, sess.ActiveWindow)
		return
	}
	if _, err := r.run("select-window", "-t", id); err != nil {
		r.warn("%s: active window not selected: %v", sess.Name, err)
	}
}

// sendCommands types each pane's restore command into its shell, so
// quitting the program leaves the user at a prompt.
func (r *restorer) sendCommands() {
	for _, pc := range r.commands {
		line, err := procs.Command(pc.restore)
		if err != nil {
			r.warn("%s: %s not restored: %v", pc.label, pc.restore.Kind, err)
			continue
		}
		if _, err := r.run("send-keys", "-t", pc.paneID, "-l", line); err != nil {
			r.warn("%s: %s not restored: %v", pc.label, pc.restore.Kind, err)
			continue
		}
		if _, err := r.run("send-keys", "-t", pc.paneID, "Enter"); err != nil {
			r.warn("%s: %s not restored: %v", pc.label, pc.restore.Kind, err)
		}
	}
}

// switchClient moves the most recently active attached client to the saved
// session, with the saved last session as its alternate, then removes the
// throwaway session the client came from if it looks auto-created.
func (r *restorer) switchClient(snap *snapshot.Snapshot) {
	saved := snap.Client
	client, err := r.c.ActiveClient(r.ctx)
	if err != nil {
		if !tmux.IsNoServer(err) {
			r.warn("client not switched: %v", err)
		}
		return
	}
	if client == nil {
		return
	}
	ids, err := r.sessionIDs()
	if err != nil {
		r.warn("client not switched: %v", err)
		return
	}
	target, ok := ids[saved.Session]
	if !ok {
		r.warn("client not switched: session %q does not exist", saved.Session)
		return
	}
	if last, ok := ids[saved.LastSession]; ok && saved.LastSession != saved.Session {
		if _, err := r.run("switch-client", "-c", client.Name, "-t", last); err != nil {
			r.warn("client last session not restored: %v", err)
		}
	}
	if _, err := r.run("switch-client", "-c", client.Name, "-t", target); err != nil {
		r.warn("client not switched to %q: %v", saved.Session, err)
		return
	}
	from := client.Session
	inSnapshot := slices.ContainsFunc(snap.Sessions, func(s snapshot.Session) bool { return s.Name == from })
	if fromID, ok := ids[from]; ok && from != saved.Session && !inSnapshot {
		r.removePlaceholder(fromID, from)
	}
}

// removePlaceholder kills the session the client was switched away from
// when it is the throwaway one tmux made on start (e.g. `tmux` with no
// arguments, then prefix C-r), and nobody else is attached to it.
func (r *restorer) removePlaceholder(id, name string) {
	f, err := r.c.DisplayFields(r.ctx, []string{"#{session_name}", "#{session_windows}", "#{window_panes}",
		"#{pane_current_command}", "#{session_attached}", "#{pane_pid}"}, "-t", id)
	if err != nil {
		r.warn("session %q: not checked for removal: %v", name, err)
		return
	}
	windows, err1 := strconv.Atoi(f[1])
	panes, err2 := strconv.Atoi(f[2])
	pid, err3 := strconv.Atoi(f[5])
	if err1 != nil || err2 != nil || err3 != nil || f[0] != name || f[4] != "0" || !looksAutoCreated(f[0], windows, panes, f[3]) {
		return
	}
	// A shell with children has a background job or a suspended program
	// (vim after C-z): not a throwaway.
	table, err := procs.LoadTable(r.ctx)
	if err != nil {
		r.warn("session %q: not checked for removal: %v", name, err)
		return
	}
	if table.HasChildren(pid) {
		r.note("kept session %q: its shell has running jobs", name)
		return
	}
	if _, err := r.run("kill-session", "-t", id); err != nil {
		r.warn("session %q: placeholder not removed: %v", name, err)
		return
	}
	r.note("removed placeholder session %q", name)
}

// looksAutoCreated reports whether a session is the kind tmux creates when
// started without a session name: a numeric name, one window, one pane, and
// a shell as the pane's current command.
func looksAutoCreated(name string, windows, panes int, command string) bool {
	if name == "" || strings.Trim(name, "0123456789") != "" {
		return false
	}
	if windows != 1 || panes != 1 {
		return false
	}
	switch strings.TrimPrefix(command, "-") {
	case "zsh", "bash", "fish", "sh", "dash", "ksh":
		return true
	}
	return false
}

// Select picks the snapshot `restore` with no FILE uses (and boot), among
// those saved on the running server's socket: the newest one from an
// earlier server, or the newest of all with latest. Returns
// snapshot.ErrNoSnapshot when nothing qualifies, including when no server
// is running.
func Select(ctx context.Context, c *tmux.Client, st *snapshot.Store, latest bool) (snapshot.Selection, error) {
	info, err := c.Server(ctx)
	switch {
	case tmux.IsNoServer(err):
		return snapshot.Selection{}, snapshot.ErrNoSnapshot
	case err != nil:
		return snapshot.Selection{}, err
	}
	current := snapshot.Server{PID: info.PID, StartTime: info.StartTime, SocketPath: info.SocketPath}
	return st.SelectForRestore(current, latest)
}
