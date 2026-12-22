package daemon_test

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/sixlive/tmux-sessions/internal/daemon"
	"github.com/sixlive/tmux-sessions/internal/save"
	"github.com/sixlive/tmux-sessions/internal/testtmux"
)

// startDaemon runs a daemon whose saves return what the test sends on the
// returned channel. stop signals it and waits for it to exit.
func startDaemon(t *testing.T, s *testtmux.Server, interval, statusFor time.Duration) (results chan<- error, stop func()) {
	t.Helper()
	ch := make(chan error)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- daemon.Run(ctx, daemon.Options{
			Client:         s.Client,
			Dir:            t.TempDir(),
			SaveInterval:   interval,
			StatusDuration: statusFor,
			Log:            io.Discard,
			Save: func(ctx context.Context) (save.Result, error) {
				select {
				case err := <-ch:
					if errors.Is(err, errUnchanged) {
						return save.Result{}, nil
					}
					return save.Result{Written: err == nil}, err
				case <-ctx.Done():
					return save.Result{}, ctx.Err()
				}
			},
		})
	}()
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := <-done; err != nil {
			t.Errorf("daemon: %v", err)
		}
	}
	t.Cleanup(stop)
	return ch, stop
}

var errUnchanged = errors.New("unchanged")

func waitStatus(t *testing.T, s *testtmux.Server, want string) {
	t.Helper()
	testtmux.WaitFor(t, 5*time.Second, "indicator "+want, func() bool {
		return s.Display("#{"+daemon.StatusOption+"}") == want
	})
}

func TestIndicatorFollowsSaves(t *testing.T) {
	s := testtmux.Start(t)
	s.NewSession("x", testtmux.TempDir(t), 80, 24)
	s.Run("set-option", "-s", daemon.StatusOption, "left by a killed daemon")
	results, stop := startDaemon(t, s, 10*time.Millisecond, time.Hour)

	waitStatus(t, s, "")
	results <- nil
	waitStatus(t, s, daemon.StatusSaved)
	results <- errors.New("disk full")
	waitStatus(t, s, daemon.StatusFailed)
	results <- errUnchanged
	waitStatus(t, s, "")
	results <- nil
	waitStatus(t, s, daemon.StatusSaved)
	stop()
	if got := s.Display("#{" + daemon.StatusOption + "}"); got != "" {
		t.Errorf("indicator still %q after the daemon exited", got)
	}
}

func TestSavedIndicatorExpires(t *testing.T) {
	s := testtmux.Start(t)
	s.NewSession("x", testtmux.TempDir(t), 80, 24)
	// The fake save blocks the loop until it gets a result, so the indicator
	// has to expire in the idle time before the second save.
	results, _ := startDaemon(t, s, 2*time.Second, 500*time.Millisecond)
	results <- nil
	waitStatus(t, s, daemon.StatusSaved)
	// No further save result is sent, so only the expiry can clear it.
	waitStatus(t, s, "")
}
