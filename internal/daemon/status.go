package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/sixlive/tmux-sessions/internal/tmux"
)

// StatusOption is the server option that tells the user's status line about
// auto-saves, as #{@tmux-sessions-status}. Setting an option makes tmux
// redraw the status line at once. An indicator, unlike display-message, does
// not cover the status line or hold up pane output while someone is typing.
const StatusOption = "@tmux-sessions-status"

// Values of StatusOption; it is unset the rest of the time.
const (
	StatusSaved  = "✓ saved"
	StatusFailed = "✗ save failed"
)

// DefaultStatusDuration is how long StatusSaved stays up.
const DefaultStatusDuration = 3 * time.Second

// ClearStatus empties the indicator.
func ClearStatus(ctx context.Context, c *tmux.Client) error {
	if err := c.UnsetServerOption(ctx, StatusOption); err != nil {
		return fmt.Errorf("clear status indicator: %w", err)
	}
	return nil
}

// showSaved flashes StatusSaved; the loop clears it when l.clear fires.
func (l *loop) showSaved(ctx context.Context) {
	l.setStatus(ctx, StatusSaved)
	l.clear = time.After(l.StatusDuration)
}

// showFailed stays up until a save succeeds.
func (l *loop) showFailed(ctx context.Context) {
	l.setStatus(ctx, StatusFailed)
	l.clear = nil
}

func (l *loop) setStatus(ctx context.Context, status string) {
	if err := l.Client.SetServerOption(ctx, StatusOption, status); err != nil {
		l.log.Printf("set status indicator: %v", err)
	}
}

func (l *loop) clearStatus(ctx context.Context) {
	l.clear = nil
	if err := ClearStatus(ctx, l.Client); err != nil {
		l.log.Print(err)
	}
}
