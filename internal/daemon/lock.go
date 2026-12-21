package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/sixlive/tmux-sessions/internal/savedir"
)

// ErrLocked means another daemon already holds the lock for this server.
var ErrLocked = errors.New("another daemon holds the lock")

var (
	unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
	lockName   = regexp.MustCompile(`^daemon-.*-([0-9]+)\.lock$`)
)

// LogPath is the shared daemon log inside the save dir.
func LogPath(dir string) string { return filepath.Join(dir, "daemon.log") }

// MaxLogSize is the size above which OpenLog starts a new log.
const MaxLogSize = 1 << 20

// OpenLog opens the daemon log in dir for appending, creating dir and the
// file as needed. A log over MaxLogSize is first renamed to daemon.log.1,
// replacing the previous one, so the log never grows without bound.
func OpenLog(dir string) (*os.File, error) {
	if err := savedir.Ensure(dir); err != nil {
		return nil, err
	}
	path := LogPath(dir)
	if fi, err := os.Stat(path); err == nil && fi.Size() > MaxLogSize {
		if err := os.Rename(path, path+".1"); err != nil {
			return nil, fmt.Errorf("rotate daemon log: %w", err)
		}
	}
	return savedir.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND)
}

// LockPath names the lock file for the server listening on socket with the
// given pid. Including the pid means a daemon left over from an earlier
// server on the same socket can never block the new server's daemon. A hash
// of the full socket path keeps names unique after sanitizing and truncating.
func LockPath(dir, socket string, pid int) string {
	sum := sha256.Sum256([]byte(socket))
	readable := strings.Trim(unsafeName.ReplaceAllString(socket, "_"), "_")
	if len(readable) > 48 {
		readable = readable[len(readable)-48:]
	}
	return filepath.Join(dir, fmt.Sprintf("daemon-%s-%s-%d.lock", readable, hex.EncodeToString(sum[:4]), pid))
}

// Lock is a held exclusive lock file. The lock lasts until Release or the
// process exits.
type Lock struct {
	f *os.File
}

// TryLock takes the exclusive lock at path without blocking and records this
// process's pid in it. It returns ErrLocked when someone else holds it.
func TryLock(path string) (*Lock, error) {
	f, err := savedir.OpenFile(path, os.O_RDWR|os.O_CREATE)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	if err := f.Truncate(0); err == nil {
		_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
	}
	return &Lock{f: f}, nil
}

// Release drops the lock and removes nothing; the file is cheap and the next
// daemon for the same server reuses it.
func (l *Lock) Release() { _ = l.f.Close() }

// Held reports whether a daemon holds the lock at path, and its pid when it
// recorded one (0 otherwise). A missing file means not held. It never
// creates the file.
func Held(path string) (pid int, held bool, err error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	switch {
	case err == nil:
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return 0, false, nil
	case errors.Is(err, syscall.EWOULDBLOCK):
		b, _ := os.ReadFile(path)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		return pid, true, nil
	default:
		return 0, false, fmt.Errorf("check lock %s: %w", path, err)
	}
}

// PIDAlive reports whether a process with this pid exists.
func PIDAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// RemoveStale deletes lock files in dir whose server pid is dead and that no
// daemon holds. Only files matching LockPath's naming pattern are touched.
func RemoveStale(dir string, alive func(pid int) bool) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var removed []string
	for _, e := range entries {
		m := lockName.FindStringSubmatch(e.Name())
		if m == nil || e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(m[1])
		if err != nil || alive(pid) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if _, held, err := Held(path); err != nil || held {
			continue
		}
		if os.Remove(path) == nil {
			removed = append(removed, path)
		}
	}
	return removed
}
