// Package daemon runs the periodic auto-save loop for one tmux server and
// guarantees at most one loop per server through a lock file.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	"github.com/sixlive/tmux-sessions/internal/save"
	"github.com/sixlive/tmux-sessions/internal/savedir"
	"github.com/sixlive/tmux-sessions/internal/tmux"
)

// DefaultLivenessInterval is how often the daemon checks its server.
const DefaultLivenessInterval = 10 * time.Second

// Options configures Run.
type Options struct {
	Client *tmux.Client
	// Dir is the save dir that holds the lock files.
	Dir          string
	SaveInterval time.Duration
	// LivenessInterval defaults to DefaultLivenessInterval; tests shorten it.
	LivenessInterval time.Duration
	// StatusDuration defaults to DefaultStatusDuration; tests shorten it.
	StatusDuration time.Duration
	// Save runs one guarded save.
	Save func(ctx context.Context) (save.Result, error)
	// Log receives timestamped lines.
	Log io.Writer
}

type loop struct {
	Options
	log *log.Logger
	pid int // the server's
	// clear fires when the saved indicator is due to go; nil otherwise.
	clear <-chan time.Time
}

// Run holds the lock for the server c talks to and saves every SaveInterval
// until the server goes away or ctx is cancelled. Neither ends with a save:
// a server that is gone has nothing left to save, and a signal usually means
// logout or shutdown, when programs are mid-exit and a save would capture a
// damaged state that the next boot restores. Run returns nil without doing
// anything when another daemon already serves this server.
func Run(ctx context.Context, o Options) error {
	if o.LivenessInterval <= 0 {
		o.LivenessInterval = DefaultLivenessInterval
	}
	if o.StatusDuration <= 0 {
		o.StatusDuration = DefaultStatusDuration
	}
	if o.SaveInterval <= 0 {
		return errors.New("save interval must be positive")
	}
	l := &loop{
		Options: o,
		log:     log.New(o.Log, fmt.Sprintf("tmux-sessions daemon[%d]: ", os.Getpid()), log.LstdFlags|log.Lmsgprefix),
	}
	srv, err := o.Client.Server(ctx)
	if err != nil {
		return fmt.Errorf("identify server: %w", err)
	}
	l.pid = srv.PID
	if err := savedir.Ensure(o.Dir); err != nil {
		return err
	}
	lock, err := TryLock(LockPath(o.Dir, srv.SocketPath, srv.PID))
	if errors.Is(err, ErrLocked) {
		return nil
	}
	if err != nil {
		return err
	}
	defer lock.Release()
	if removed := RemoveStale(o.Dir, PIDAlive); len(removed) > 0 {
		l.log.Printf("removed %d stale lock file(s)", len(removed))
	}
	l.log.Printf("started for server pid %d on %s (save every %s)", srv.PID, srv.SocketPath, o.SaveInterval)
	l.run(ctx)
	l.log.Print("exiting")
	return nil
}

func (l *loop) run(ctx context.Context) {
	// A daemon that was killed may have left its indicator up.
	l.clearStatus(ctx)
	saveT := time.NewTicker(l.SaveInterval)
	defer saveT.Stop()
	liveT := time.NewTicker(l.LivenessInterval)
	defer liveT.Stop()
	for {
		select {
		case <-ctx.Done():
			l.log.Print("signal received; exiting without a save")
			// ctx is done, but the server may well live on.
			l.clearStatus(context.WithoutCancel(ctx))
			return
		case <-liveT.C:
			if !l.sameServer(ctx) {
				l.log.Printf("server pid %d is gone; nothing left to save", l.pid)
				return
			}
		case <-saveT.C:
			l.save(ctx)
		case <-l.clear:
			l.clearStatus(ctx)
		}
	}
}

// sameServer reports whether the server still answers with our pid. Errors
// other than "no server" (a slow tmux, say) count as still alive: leaving
// early on a hiccup would silently stop auto-save.
func (l *loop) sameServer(ctx context.Context) bool {
	srv, err := l.Client.Server(ctx)
	switch {
	case err == nil:
		return srv.PID == l.pid
	case tmux.IsNoServer(err):
		return false
	default:
		l.log.Printf("liveness check failed: %v", err)
		return true
	}
}

func (l *loop) save(ctx context.Context) {
	res, err := l.Save(ctx)
	for _, w := range res.Warnings {
		l.log.Printf("warning: %s", w)
	}
	switch {
	case errors.Is(err, save.ErrNoSessions):
		l.log.Print("periodic save skipped: server has no sessions")
	case err != nil:
		l.log.Printf("periodic save failed: %v", err)
		l.showFailed(ctx)
	case res.Written:
		l.log.Printf("periodic save wrote %s", res.Path)
		l.showSaved(ctx)
	default:
		l.log.Print("periodic save: unchanged")
		l.clearStatus(ctx)
	}
}
