package daemon

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLockPathKeyedBySocketAndPid(t *testing.T) {
	dir := "/d"
	a := LockPath(dir, "/tmp/tmux-1/default", 100)
	if a == LockPath(dir, "/tmp/tmux-1/default", 101) {
		t.Error("pid does not change the lock path")
	}
	if a == LockPath(dir, "/tmp/tmux-1/other", 100) {
		t.Error("socket does not change the lock path")
	}
	// Sanitizing alone would map these to the same name.
	if LockPath(dir, "/a/b", 1) == LockPath(dir, "/a_b", 1) {
		t.Error("paths that sanitize alike collide")
	}
	long := LockPath(dir, "/"+strings.Repeat("x", 500), 1)
	if len(filepath.Base(long)) > 120 {
		t.Errorf("long socket gives name of length %d", len(filepath.Base(long)))
	}
	if !lockName.MatchString(filepath.Base(a)) {
		t.Errorf("%q does not match the stale-cleanup pattern", a)
	}
}

func TestTryLockExclusiveAndHeld(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon-x-ab-1.lock")
	if _, held, err := Held(path); err != nil || held {
		t.Fatalf("missing file: held=%v err=%v", held, err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("Held created the file")
	}
	l, err := TryLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TryLock(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("second lock: %v, want ErrLocked", err)
	}
	pid, held, err := Held(path)
	if err != nil || !held || pid != os.Getpid() {
		t.Fatalf("Held = %d, %v, %v", pid, held, err)
	}
	l.Release()
	if _, held, _ := Held(path); held {
		t.Fatal("still held after Release")
	}
	l2, err := TryLock(path)
	if err != nil {
		t.Fatalf("relock after release: %v", err)
	}
	l2.Release()
}

func TestRemoveStale(t *testing.T) {
	dir := t.TempDir()
	touch := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	dead := touch("daemon-a-11111111-111.lock")
	alive := touch("daemon-a-11111111-222.lock")
	other := touch("something-111.lock") // not ours
	snap := touch("20240101T000000Z.json")
	heldPath := touch("daemon-a-11111111-333.lock")
	l, err := TryLock(heldPath)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()

	removed := RemoveStale(dir, func(pid int) bool { return pid == 222 })
	if len(removed) != 1 || removed[0] != dead {
		t.Fatalf("removed %v, want only %s", removed, dead)
	}
	for _, keep := range []string{alive, other, snap, heldPath} {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("%s was removed: %v", keep, err)
		}
	}
}

func TestOpenLogCreatesPrivateFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "save")
	f, err := OpenLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	for path, want := range map[string]os.FileMode{dir: 0o700, LogPath(dir): 0o600} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s: mode %v, want %v", path, fi.Mode().Perm(), want)
		}
	}
	// A log left world-readable by an older version is tightened.
	if err := os.Chmod(LogPath(dir), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err = OpenLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if fi, err := os.Stat(LogPath(dir)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("reopened log: %v %v", fi, err)
	}
}

func TestOpenLogRotatesLargeLog(t *testing.T) {
	dir := t.TempDir()
	path := LogPath(dir)
	write := func(p string, n int) {
		t.Helper()
		if err := os.WriteFile(p, []byte(strings.Repeat("x", n)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	size := func(p string) int64 {
		t.Helper()
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	open := func() {
		t.Helper()
		f, err := OpenLog(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString("new\n"); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}

	write(path, MaxLogSize)
	open()
	if got := size(path); got != MaxLogSize+4 {
		t.Fatalf("log at the limit was rotated: size %d", got)
	}
	if _, err := os.Stat(path + ".1"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("daemon.log.1 exists too early: %v", err)
	}

	write(path+".1", 10) // an older rotation, replaced
	open()
	if got := size(path + ".1"); got != MaxLogSize+4 {
		t.Errorf("daemon.log.1 size %d, want the previous log's %d", got, MaxLogSize+4)
	}
	if got := size(path); got != 4 {
		t.Errorf("new log size %d, want 4", got)
	}
}
