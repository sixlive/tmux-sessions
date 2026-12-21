package snapshot

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sixlive/tmux-sessions/internal/savedir"
)

// LastName is the copy of the newest snapshot.
const LastName = "last.json"

const (
	filePrefix = "snapshot-"
	fileSuffix = ".json"
	timeLayout = "20060102T150405Z"
)

// ErrNoSnapshot means the store has no snapshot to offer.
var ErrNoSnapshot = errors.New("no snapshot")

// Store is a directory of snapshots.
type Store struct {
	Dir string
	Now func() time.Time // defaults to time.Now
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// FileName returns the file name for a snapshot saved at t.
func FileName(t time.Time) string {
	return filePrefix + t.UTC().Format(timeLayout) + fileSuffix
}

// Entry is one snapshot file.
type Entry struct {
	Name string
	Path string
	Time time.Time // from the file name
}

// WriteResult says what Write did.
type WriteResult struct {
	Path    string // the snapshot file (the existing one when unchanged)
	Written bool   // false when the content equalled last.json
}

// Write stores snap unless its content (ignoring saved_at) equals the
// current last snapshot, then replaces last.json with a copy of it. Both
// files are written to a temp file and renamed into place, so a reader never
// sees a partial file.
//
// last.json is a copy rather than a symlink: on macOS (APFS), renaming a new
// symlink over an old one is not atomic for concurrent readers, whose open
// or readlink can fail with EINVAL mid-rename. Renaming a regular file is.
func (s *Store) Write(snap *Snapshot) (WriteResult, error) {
	if err := savedir.Ensure(s.Dir); err != nil {
		return WriteResult{}, err
	}
	if prev, err := ReadFile(s.LastPath()); err == nil && SameContent(prev, snap) {
		return WriteResult{Path: s.newestPath()}, nil
	}
	data, err := Marshal(snap)
	if err != nil {
		return WriteResult{}, err
	}
	path := filepath.Join(s.Dir, FileName(snap.SavedAt))
	if err := writeFileAtomic(path, data); err != nil {
		return WriteResult{}, err
	}
	if err := writeFileAtomic(s.LastPath(), data); err != nil {
		return WriteResult{}, err
	}
	return WriteResult{Path: path, Written: true}, nil
}

func (s *Store) newestPath() string {
	if entries, err := s.List(); err == nil && len(entries) > 0 {
		return entries[0].Path
	}
	return s.LastPath()
}

func writeFileAtomic(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	f, err := savedir.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("write snapshot: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}()
	if _, err = f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write snapshot: %w", err)
	}
	if err = f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync snapshot: %w", err)
	}
	if err = f.Close(); err != nil {
		return fmt.Errorf("close snapshot: %w", err)
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return fmt.Errorf("publish snapshot: %w", err)
	}
	syncDir(dir)
	return nil
}

// syncDir makes a rename durable. Failure only weakens crash safety, so it
// is not reported.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

// LastPath is the path of last.json, a copy of the newest snapshot.
func (s *Store) LastPath() string { return filepath.Join(s.Dir, LastName) }

// List returns snapshot files, newest first.
func (s *Store) List() ([]Entry, error) {
	dirents, err := os.ReadDir(s.Dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("list snapshots: %w", err)
	}
	var entries []Entry
	for _, d := range dirents {
		t, ok := parseFileName(d.Name())
		if !ok || !d.Type().IsRegular() {
			continue
		}
		entries = append(entries, Entry{Name: d.Name(), Path: filepath.Join(s.Dir, d.Name()), Time: t})
	}
	slices.SortFunc(entries, func(a, b Entry) int { return b.Time.Compare(a.Time) })
	return entries, nil
}

func parseFileName(name string) (time.Time, bool) {
	if !strings.HasPrefix(name, filePrefix) || !strings.HasSuffix(name, fileSuffix) {
		return time.Time{}, false
	}
	t, err := time.Parse(timeLayout, strings.TrimSuffix(strings.TrimPrefix(name, filePrefix), fileSuffix))
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// Prune deletes snapshots older than keepDays, always keeping the newest
// keepMin (at least one). It returns the deleted paths.
func (s *Store) Prune(keepDays, keepMin int) ([]string, error) {
	entries, err := s.List()
	if err != nil {
		return nil, err
	}
	keepMin = max(keepMin, 1)
	cutoff := s.now().Add(-time.Duration(keepDays) * 24 * time.Hour)
	var removed []string
	for i, e := range entries {
		if i < keepMin || !e.Time.Before(cutoff) {
			continue
		}
		if err := os.Remove(e.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return removed, fmt.Errorf("prune %s: %w", e.Name, err)
		}
		removed = append(removed, e.Path)
	}
	return removed, nil
}

// ReadFile reads one snapshot file.
func ReadFile(path string) (*Snapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read snapshot: %w", err)
	}
	snap, err := Unmarshal(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return snap, nil
}

// Resolve turns a FILE argument into a path: "last" means last.json; a bare file name is looked up in the store; anything with a path
// separator is used as given.
func (s *Store) Resolve(arg string) (string, error) {
	switch {
	case arg == "last":
		if _, err := os.Stat(s.LastPath()); errors.Is(err, fs.ErrNotExist) {
			return "", ErrNoSnapshot
		}
		return s.LastPath(), nil
	case strings.ContainsRune(arg, filepath.Separator):
		return arg, nil
	default:
		return filepath.Join(s.Dir, arg), nil
	}
}

// Selection is the snapshot restore picked.
type Selection struct {
	Path     string
	Snapshot *Snapshot
	// Unreadable lists snapshot files skipped because they failed to load.
	Unreadable []error
}

// SelectForRestore picks what `restore` with no FILE restores, among the
// snapshots saved on current's socket only (another server, such as
// `tmux -L scratch`, keeps its own history; snapshots without a socket path
// never qualify): the newest one from a server other than current, i.e. the
// last state before this server started. Auto-save runs on a fresh server
// too, so its own nearly empty saves must not win. With latest, the newest
// snapshot for the socket wins regardless. Returns ErrNoSnapshot when
// nothing qualifies.
func (s *Store) SelectForRestore(current Server, latest bool) (Selection, error) {
	entries, err := s.List()
	if err != nil {
		return Selection{}, err
	}
	var sel Selection
	for _, e := range entries {
		snap, err := ReadFile(e.Path)
		if err != nil {
			sel.Unreadable = append(sel.Unreadable, err)
			continue
		}
		if current.SocketPath == "" || snap.Server.SocketPath != current.SocketPath {
			continue
		}
		if latest || snap.Server != current {
			sel.Path, sel.Snapshot = e.Path, snap
			return sel, nil
		}
	}
	return sel, ErrNoSnapshot
}
