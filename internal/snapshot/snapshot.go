// Package snapshot defines the saved-state JSON model and stores snapshots
// on disk.
package snapshot

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"
)

// Version is the snapshot format version this build reads and writes.
const Version = 1

// Snapshot is one saved server state. Field names are part of the format.
type Snapshot struct {
	Version     int       `json:"version"`
	SavedAt     time.Time `json:"saved_at"`
	TmuxVersion string    `json:"tmux_version"`
	Server      Server    `json:"server"`
	Sessions    []Session `json:"sessions"`
	Client      *Client   `json:"client"`
}

// Server identifies the tmux server instance a snapshot came from.
type Server struct {
	PID       int   `json:"pid"`
	StartTime int64 `json:"start_time"`
	// SocketPath is empty in snapshots written before it was recorded;
	// restore selection ignores those.
	SocketPath string `json:"socket_path"`
}

// Session is one tmux session.
type Session struct {
	Name         string   `json:"name"`
	Path         string   `json:"path"`
	ActiveWindow int      `json:"active_window"`
	LastWindow   *int     `json:"last_window"`
	Windows      []Window `json:"windows"`
}

// Window is one window in a session.
type Window struct {
	Index           int    `json:"index"`
	Name            string `json:"name"`
	AutomaticRename bool   `json:"automatic_rename"`
	Layout          string `json:"layout"`
	Active          bool   `json:"active"`
	Zoomed          bool   `json:"zoomed"`
	Panes           []Pane `json:"panes"`
}

// Pane is one pane in a window.
type Pane struct {
	Index   int      `json:"index"`
	Title   string   `json:"title"`
	CWD     string   `json:"cwd"`
	Active  bool     `json:"active"`
	Command string   `json:"command"`
	Restore *Restore `json:"restore"`
}

// Kind names the strategy that decided a pane's restore command.
type Kind string

// Restore kinds.
const (
	KindClaude  Kind = "claude"
	KindNvim    Kind = "nvim"
	KindCommand Kind = "command"
)

// Restore is a pane's "restore" object: the program to relaunch in the
// pane's shell. Nil in a Pane means a plain shell.
type Restore struct {
	Kind      Kind     `json:"kind"`
	Argv      []string `json:"argv"`
	SessionID string   `json:"session_id,omitempty"` // claude only
}

// Client is where the most recently active client was.
type Client struct {
	Session     string `json:"session"`
	LastSession string `json:"last_session"`
}

// PaneCount returns the number of panes across all sessions.
func (s *Snapshot) PaneCount() int {
	n := 0
	for _, sess := range s.Sessions {
		for _, w := range sess.Windows {
			n += len(w.Panes)
		}
	}
	return n
}

// Marshal encodes s as indented JSON.
func Marshal(s *Snapshot) ([]byte, error) {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode snapshot: %w", err)
	}
	return append(b, '\n'), nil
}

// Unmarshal decodes and version-checks a snapshot.
func Unmarshal(data []byte) (*Snapshot, error) {
	var s Snapshot
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("decode snapshot: %w", err)
	}
	if s.Version != Version {
		return nil, fmt.Errorf("unsupported snapshot version %d (want %d)", s.Version, Version)
	}
	return &s, nil
}

// SameContent reports whether a and b are equal apart from saved_at.
func SameContent(a, b *Snapshot) bool {
	ac, bc := *a, *b
	ac.SavedAt, bc.SavedAt = time.Time{}, time.Time{}
	ab, err1 := json.Marshal(ac)
	bb, err2 := json.Marshal(bc)
	return err1 == nil && err2 == nil && bytes.Equal(ab, bb)
}
