package snapshot

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The example from docs/spec.md, plus a restore object: field names are
// binding, so decoding and re-encoding must give back the same document.
const specExample = `{
  "version": 1,
  "saved_at": "2026-12-21T16:30:10Z",
  "tmux_version": "3.8",
  "server": { "pid": 30094, "start_time": 1797889142, "socket_path": "/private/tmp/tmux-501/default" },
  "sessions": [
    {
      "name": "handled",
      "path": "/Users/x/code/handled",
      "active_window": 1,
      "last_window": null,
      "windows": [
        {
          "index": 1,
          "name": "zsh",
          "automatic_rename": true,
          "layout": "b25d,157x43,0,0,1",
          "active": true,
          "zoomed": false,
          "panes": [
            {
              "index": 1,
              "title": "",
              "cwd": "/Users/x/code/handled",
              "active": true,
              "command": "zsh",
              "restore": null
            },
            {
              "index": 2,
              "title": "t",
              "cwd": "/",
              "active": false,
              "command": "claude",
              "restore": { "kind": "claude", "argv": ["claude", "--resume", "abc"], "session_id": "abc" }
            }
          ]
        }
      ]
    }
  ]
}`

func TestFieldNamesMatchSpec(t *testing.T) {
	snap, err := Unmarshal([]byte(specExample))
	if err != nil {
		t.Fatal(err)
	}
	if snap.Sessions[0].Windows[0].Panes[1].Restore.SessionID != "abc" || snap.Server.StartTime != 1797889142 ||
		snap.Server.SocketPath != "/private/tmp/tmux-501/default" {
		t.Fatalf("decoded wrong: %+v", snap)
	}
	out, err := Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var want, got any
	if err := json.Unmarshal([]byte(specExample), &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("re-encoded document differs:\n%s", out)
	}
}

// Snapshots written before client tracking was removed must stay restorable.
func TestUnmarshalIgnoresOldClientField(t *testing.T) {
	old := strings.TrimSuffix(specExample, "\n}") + `,
  "client": { "session": "handled", "last_session": "iris" }
}`
	got, err := Unmarshal([]byte(old))
	if err != nil {
		t.Fatal(err)
	}
	want, err := Unmarshal([]byte(specExample))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestUnmarshalRejectsOtherVersions(t *testing.T) {
	if _, err := Unmarshal([]byte(`{"version": 2}`)); err == nil {
		t.Fatal("want error for version 2")
	}
	if _, err := Unmarshal([]byte(`{`)); err == nil {
		t.Fatal("want error for bad json")
	}
}

var t0 = time.Date(2026, 12, 21, 16, 30, 10, 0, time.UTC)

const sock = "/tmp/tmux-1/default"

func sample(at time.Time, title string) *Snapshot {
	return &Snapshot{
		Version:     Version,
		SavedAt:     at,
		TmuxVersion: "3.8",
		Server:      Server{PID: 10, StartTime: 1000, SocketPath: sock},
		Sessions: []Session{{
			Name: "s", Path: "/p", ActiveWindow: 0,
			Windows: []Window{{Index: 0, Name: "w", Layout: "x", Active: true,
				Panes: []Pane{{Index: 0, Title: title, CWD: "/p", Active: true, Command: "sh",
					Restore: &Restore{Kind: KindCommand, Argv: []string{"top"}}}}}},
		}},
	}
}

func TestWriteCreatesFileAndLastLink(t *testing.T) {
	st := &Store{Dir: filepath.Join(t.TempDir(), "nested", "saves")}
	res, err := st.Write(sample(t0, ""))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Written || filepath.Base(res.Path) != "snapshot-20261221T163010Z.json" {
		t.Fatalf("result %+v", res)
	}
	assertLastIs(t, st, res.Path)
	got, err := ReadFile(filepath.Join(st.Dir, LastName))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, sample(t0, "")) {
		t.Fatalf("round trip differs: %+v", got)
	}
	for path, want := range map[string]os.FileMode{st.Dir: 0o700, res.Path: 0o600, st.LastPath(): 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s: mode %v, want %v", path, info.Mode().Perm(), want)
		}
	}
	assertNoTempFiles(t, st.Dir)
}

func TestWriteDedupesIgnoringSavedAt(t *testing.T) {
	st := &Store{Dir: t.TempDir()}
	first, err := st.Write(sample(t0, ""))
	if err != nil {
		t.Fatal(err)
	}
	res, err := st.Write(sample(t0.Add(time.Minute), ""))
	if err != nil {
		t.Fatal(err)
	}
	if res.Written || res.Path != first.Path {
		t.Fatalf("identical content should not be written: %+v", res)
	}
	if n := countSnapshots(t, st); n != 1 {
		t.Fatalf("%d snapshot files, want 1", n)
	}

	changed, err := st.Write(sample(t0.Add(2*time.Minute), "new title"))
	if err != nil {
		t.Fatal(err)
	}
	if !changed.Written || changed.Path == first.Path {
		t.Fatalf("changed content must be written: %+v", changed)
	}
	assertLastIs(t, st, changed.Path)
	if n := countSnapshots(t, st); n != 2 {
		t.Fatalf("%d snapshot files, want 2", n)
	}
}

func TestWriteIsNotDedupedAcrossServers(t *testing.T) {
	st := &Store{Dir: t.TempDir()}
	if _, err := st.Write(sample(t0, "")); err != nil {
		t.Fatal(err)
	}
	other := sample(t0.Add(time.Minute), "")
	other.Server.PID = 11
	res, err := st.Write(other)
	if err != nil || !res.Written {
		t.Fatalf("snapshot from a new server must be written: %+v %v", res, err)
	}
}

// Readers polling last.json while saves run must always get a complete
// snapshot: the file and the link are both replaced by rename.
func TestWriteIsAtomicForConcurrentReaders(t *testing.T) {
	st := &Store{Dir: t.TempDir()}
	if _, err := st.Write(sample(t0, "start")); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var readErr error
	reads := 0
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := ReadFile(st.LastPath()); err != nil {
				readErr = err
				return
			}
			reads++
		}
	}()
	for i := range 50 {
		if _, err := st.Write(sample(t0.Add(time.Duration(i+1)*time.Second), strings.Repeat("x", i))); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
	if readErr != nil {
		t.Fatalf("reader saw a broken snapshot after %d reads: %v", reads, readErr)
	}
	assertNoTempFiles(t, st.Dir)
}

func TestListNewestFirstIgnoringOtherFiles(t *testing.T) {
	st := &Store{Dir: t.TempDir()}
	for _, h := range []int{3, 1, 2} {
		if _, err := st.Write(sample(t0.Add(time.Duration(h)*time.Hour), string(rune('a'+h)))); err != nil {
			t.Fatal(err)
		}
	}
	for _, junk := range []string{"daemon.log", "snapshot-garbage.json", "snapshot-20261221T163010Z.txt"} {
		if err := os.WriteFile(filepath.Join(st.Dir, junk), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := st.List()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name)
	}
	want := []string{FileName(t0.Add(3 * time.Hour)), FileName(t0.Add(2 * time.Hour)), FileName(t0.Add(time.Hour))}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	empty := &Store{Dir: filepath.Join(t.TempDir(), "missing")}
	if e, err := empty.List(); err != nil || len(e) != 0 {
		t.Fatalf("missing dir: %v %v", e, err)
	}
}

func TestPruneKeepsYoungAndNewestMin(t *testing.T) {
	now := t0
	st := &Store{Dir: t.TempDir(), Now: func() time.Time { return now }}
	ages := []int{60, 50, 40, 2, 1} // days old, written oldest first
	for i, d := range ages {
		if _, err := st.Write(sample(now.Add(-time.Duration(d)*24*time.Hour), string(rune('a'+i)))); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := st.Prune(30, 3)
	if err != nil {
		t.Fatal(err)
	}
	wantRemoved := []string{
		filepath.Join(st.Dir, FileName(now.Add(-50*24*time.Hour))),
		filepath.Join(st.Dir, FileName(now.Add(-60*24*time.Hour))),
	}
	if !slices.Equal(removed, wantRemoved) {
		t.Fatalf("removed %v, want %v", removed, wantRemoved)
	}
	if n := countSnapshots(t, st); n != 3 {
		t.Fatalf("%d left, want 3 (two young + one old kept by keep_min)", n)
	}

	// Everything young: nothing goes, however many there are.
	removed, err = st.Prune(365, 1)
	if err != nil || len(removed) != 0 {
		t.Fatalf("removed %v %v", removed, err)
	}
	// keep_days 0: only keep_min survive.
	removed, err = st.Prune(0, 1)
	if err != nil || len(removed) != 2 {
		t.Fatalf("removed %v %v", removed, err)
	}
	if _, err := os.Stat(filepath.Join(st.Dir, FileName(now.Add(-24*time.Hour)))); err != nil {
		t.Fatalf("newest snapshot was pruned: %v", err)
	}
	// keep_min below 1 still keeps the newest.
	if removed, err := st.Prune(0, 0); err != nil || len(removed) != 0 {
		t.Fatalf("removed %v %v", removed, err)
	}
}

func TestResolve(t *testing.T) {
	st := &Store{Dir: t.TempDir()}
	if _, err := st.Resolve("last"); !errors.Is(err, ErrNoSnapshot) {
		t.Fatalf("empty store last: %v", err)
	}
	res, _ := st.Write(sample(t0, ""))
	assertLastIs(t, st, res.Path)
	if p, err := st.Resolve("last"); err != nil || p != filepath.Join(st.Dir, LastName) {
		t.Fatalf("last -> %q %v", p, err)
	}
	if p, _ := st.Resolve("snapshot-x.json"); p != filepath.Join(st.Dir, "snapshot-x.json") {
		t.Fatalf("bare name -> %q", p)
	}
	if p, _ := st.Resolve("/abs/file.json"); p != "/abs/file.json" {
		t.Fatalf("path -> %q", p)
	}
}

func TestSelectForRestore(t *testing.T) {
	title := func(sel Selection) string { return sel.Snapshot.Sessions[0].Windows[0].Panes[0].Title }
	st := &Store{Dir: t.TempDir()}
	old := sample(t0, "old server")
	old.Server = Server{PID: 1, StartTime: 100, SocketPath: sock}
	older := sample(t0.Add(-time.Hour), "older server")
	older.Server = Server{PID: 2, StartTime: 50, SocketPath: sock}
	cur1 := sample(t0.Add(time.Hour), "current a")
	cur1.Server = Server{PID: 3, StartTime: 200, SocketPath: sock}
	cur2 := sample(t0.Add(2*time.Hour), "current b")
	cur2.Server = cur1.Server
	// Newer than everything, but from other sockets or of unknown origin.
	scratch := sample(t0.Add(3*time.Hour), "other socket")
	scratch.Server = Server{PID: 4, StartTime: 300, SocketPath: "/tmp/tmux-1/scratch"}
	unknown := sample(t0.Add(4*time.Hour), "no socket recorded")
	unknown.Server = Server{PID: 5, StartTime: 400}
	for _, s := range []*Snapshot{older, old, cur1, cur2, scratch, unknown} {
		if _, err := st.Write(s); err != nil {
			t.Fatal(err)
		}
	}
	current := Server{PID: 3, StartTime: 200, SocketPath: sock}

	sel, err := st.SelectForRestore(current, false)
	if err != nil || title(sel) != "old server" {
		t.Fatalf("default must skip the current server's and other sockets' snapshots: %+v %v", sel, err)
	}
	sel, err = st.SelectForRestore(current, true)
	if err != nil || title(sel) != "current b" {
		t.Fatalf("latest must take the newest on this socket: %+v %v", sel, err)
	}
	// A server restarted with a reused pid still differs by start_time.
	sel, err = st.SelectForRestore(Server{PID: 3, StartTime: 999, SocketPath: sock}, false)
	if err != nil || title(sel) != "current b" {
		t.Fatalf("pid reuse: %+v %v", sel, err)
	}
	sel, err = st.SelectForRestore(Server{PID: 9, StartTime: 900, SocketPath: "/tmp/tmux-1/scratch"}, false)
	if err != nil || title(sel) != "other socket" {
		t.Fatalf("other socket picks its own: %+v %v", sel, err)
	}
	if _, err := st.SelectForRestore(Server{PID: 9, StartTime: 900, SocketPath: "/tmp/tmux-1/new"}, true); !errors.Is(err, ErrNoSnapshot) {
		t.Fatalf("socket with no snapshots: err = %v, want ErrNoSnapshot", err)
	}
	if _, err := st.SelectForRestore(Server{PID: 9, StartTime: 900}, true); !errors.Is(err, ErrNoSnapshot) {
		t.Fatalf("unknown socket: err = %v, want ErrNoSnapshot", err)
	}

	only := &Store{Dir: t.TempDir()}
	if _, err := only.Write(cur1); err != nil {
		t.Fatal(err)
	}
	if _, err := only.SelectForRestore(current, false); !errors.Is(err, ErrNoSnapshot) {
		t.Fatalf("only current-server snapshots: err = %v, want ErrNoSnapshot", err)
	}
	if _, err := (&Store{Dir: t.TempDir()}).SelectForRestore(current, true); !errors.Is(err, ErrNoSnapshot) {
		t.Fatalf("empty store: %v", err)
	}
}

func TestSelectForRestoreSkipsUnreadable(t *testing.T) {
	st := &Store{Dir: t.TempDir()}
	good := sample(t0, "good")
	if _, err := st.Write(good); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(st.Dir, FileName(t0.Add(time.Hour)))
	if err := os.WriteFile(bad, []byte("{trunc"), 0o600); err != nil {
		t.Fatal(err)
	}
	sel, err := st.SelectForRestore(Server{SocketPath: sock}, true)
	if err != nil || sel.Snapshot.Sessions[0].Windows[0].Panes[0].Title != "good" || len(sel.Unreadable) != 1 {
		t.Fatalf("%+v %v", sel, err)
	}
}

func countSnapshots(t *testing.T, st *Store) int {
	t.Helper()
	e, err := st.List()
	if err != nil {
		t.Fatal(err)
	}
	return len(e)
}

func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	var tmp []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(d.Name(), ".tmp-") {
			tmp = append(tmp, d.Name())
		}
		return nil
	})
	if len(tmp) > 0 {
		t.Fatalf("temp files left behind: %v", tmp)
	}
}

// assertLastIs checks last.json holds exactly the bytes of path.
func assertLastIs(t *testing.T, st *Store, path string) {
	t.Helper()
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(st.LastPath())
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("last.json does not match %s", filepath.Base(path))
	}
}
