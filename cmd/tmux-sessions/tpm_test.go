package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sixlive/tmux-sessions/internal/testtmux"
)

// tpmEnv is a TPM-style install: a plugin checkout (a git repo holding the
// plugin script and install.sh), a release directory laid out like the
// GitHub release assets, and an isolated tmux server whose PATH the test
// controls.
type tpmEnv struct {
	t       *testing.T
	plugin  string
	release string
	srv     *testtmux.Server
}

// newTPMEnv builds the fixture. pluginName is the plugin dir's name, so a
// test can put a space in it. withPathBin puts a tmux-sessions binary on the
// server's PATH; otherwise PATH holds only tmux and the system tools.
func newTPMEnv(t *testing.T, pluginName string, withPathBin bool) *tpmEnv {
	t.Helper()
	testtmux.Require(t)
	root := testtmux.TempDir(t)
	e := &tpmEnv{t: t, plugin: filepath.Join(root, pluginName), release: filepath.Join(root, "release")}

	tmuxPath, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal(err)
	}
	// The developer's real binary lives in ~/.local/bin; PATH must never
	// reach it, and must not reach any other tmux-sessions either.
	path := filepath.Dir(tmuxPath) + ":/usr/bin:/bin"
	if withPathBin {
		path = binDir + ":" + path
	}
	t.Setenv("PATH", path)
	if !withPathBin {
		if found, err := exec.LookPath("tmux-sessions"); err == nil {
			t.Fatalf("tmux-sessions unexpectedly on the test PATH: %s", found)
		}
	}
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("TMUX_SESSIONS_DOWNLOAD_BASE", "file://"+e.release)
	t.Setenv(livenessEnv, "200ms")

	e.writeRelease()
	e.initPlugin()
	e.srv = testtmux.Start(t)
	t.Cleanup(func() {
		// Registered after Start, so it runs before the server is killed.
		(&bootEnv{dir: filepath.Join(root, "data", "tmux-sessions")}).killDaemons()
	})
	return e
}

// writeRelease packages the test binary exactly like `make dist`.
func (e *tpmEnv) writeRelease() {
	e.t.Helper()
	name := fmt.Sprintf("tmux-sessions_%s_%s", runtime.GOOS, runtime.GOARCH)
	body, err := os.ReadFile(binPath)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := os.MkdirAll(e.release, 0o755); err != nil {
		e.t.Fatal(err)
	}
	archive := filepath.Join(e.release, name+".tar.gz")
	f, err := os.Create(archive)
	if err != nil {
		e.t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, h := range []*tar.Header{
		{Name: name + "/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: name + "/tmux-sessions", Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(body))},
	} {
		if err := tw.WriteHeader(h); err != nil {
			e.t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write(body); err != nil {
				e.t.Fatal(err)
			}
		}
	}
	for _, c := range []interface{ Close() error }{tw, gz, f} {
		if err := c.Close(); err != nil {
			e.t.Fatal(err)
		}
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		e.t.Fatal(err)
	}
	sums := fmt.Sprintf("%x  %s.tar.gz\n", sha256.Sum256(data), name)
	if err := os.WriteFile(filepath.Join(e.release, "checksums.txt"), []byte(sums), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *tpmEnv) initPlugin() {
	e.t.Helper()
	if err := os.MkdirAll(e.plugin, 0o755); err != nil {
		e.t.Fatal(err)
	}
	for _, f := range []string{"tmux-sessions.tmux", "install.sh"} {
		body, err := os.ReadFile(filepath.Join("..", "..", f))
		if err != nil {
			e.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(e.plugin, f), body, 0o755); err != nil {
			e.t.Fatal(err)
		}
	}
	e.git("init", "-q")
	e.commit("initial")
}

func (e *tpmEnv) git(args ...string) string {
	e.t.Helper()
	full := append([]string{"-C", e.plugin, "-c", "user.name=test", "-c", "user.email=test@example.com",
		"-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)
	cmd := exec.Command("git", full...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		e.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func (e *tpmEnv) commit(msg string) {
	e.t.Helper()
	e.git("add", "-A")
	e.git("commit", "-q", "--allow-empty", "-m", msg)
}

// load runs the plugin script the way TPM does, through run-shell on the
// isolated server, and returns what run-shell reported.
func (e *tpmEnv) load() string {
	e.t.Helper()
	script := filepath.Join(e.plugin, "tmux-sessions.tmux")
	out, _ := e.srv.Client.Run(e.t.Context(), "run-shell", "'"+strings.ReplaceAll(script, "'", `'\''`)+"'")
	return out
}

func (e *tpmEnv) managedBin() string { return filepath.Join(e.plugin, "bin", "tmux-sessions") }
func (e *tpmEnv) sourceFile() string { return filepath.Join(e.plugin, "bin", ".source") }

func (e *tpmEnv) restored() string {
	e.t.Helper()
	out, _ := e.srv.Client.Run(e.t.Context(), "show-options", "-sqv", "@tmux-sessions-restored")
	return strings.TrimSpace(out)
}

// binding returns the tmux-sessions command bound to prefix key.
func (e *tpmEnv) binding(key string) string {
	e.t.Helper()
	return e.srv.Run("list-keys", "-T", "prefix", key)
}

func (e *tpmEnv) requireBound(wantBin string) {
	e.t.Helper()
	if got := e.restored(); got != "1" {
		e.t.Fatalf("boot did not run: @tmux-sessions-restored = %q", got)
	}
	for key, sub := range map[string]string{"C-s": "save --notify", "C-r": "restore --notify"} {
		b := e.binding(key)
		if !strings.Contains(b, "'"+wantBin+"' "+sub) {
			e.t.Errorf("binding %s = %q, want '%s' %s", key, b, wantBin, sub)
		}
	}
}

func (e *tpmEnv) head() string { return e.git("rev-parse", "HEAD") }

func TestTPMUsesBinaryOnPath(t *testing.T) {
	e := newTPMEnv(t, "tmux-sessions", true)
	e.load()
	e.requireBound(binPath)
	if _, err := os.Stat(filepath.Join(e.plugin, "bin")); err == nil {
		t.Error("plugin downloaded a binary although tmux-sessions is on PATH")
	}
}

func TestTPMDownloadsWhenNoBinaryOnPath(t *testing.T) {
	e := newTPMEnv(t, "tmux-sessions", false)
	e.load()
	e.requireBound(e.managedBin())
	if got, err := os.ReadFile(e.sourceFile()); err != nil || strings.TrimSpace(string(got)) != e.head() {
		t.Errorf(".source = %q (err %v), want HEAD %s", got, err, e.head())
	}
	if out, err := exec.Command(e.managedBin(), "version").Output(); err != nil || len(out) == 0 {
		t.Errorf("downloaded binary does not run: %v", err)
	}
}

func TestTPMSkipsDownloadWhenHeadUnchanged(t *testing.T) {
	e := newTPMEnv(t, "tmux-sessions", false)
	e.load()
	before, err := os.Stat(e.managedBin())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(e.release); err != nil {
		t.Fatal(err)
	}
	e.srv.Restart()
	e.srv.NewSession("tpm", e.plugin, 80, 24)
	client := e.srv.AttachControl("tpm")
	e.load()
	e.requireBound(e.managedBin())
	if msgs := e.srv.Run("show-messages", "-t", client); strings.Contains(msgs, "download failed") {
		t.Errorf("plugin tried to download although HEAD is unchanged: %q", msgs)
	}
	after, err := os.Stat(e.managedBin())
	if err != nil || !os.SameFile(before, after) {
		t.Errorf("binary was replaced although HEAD is unchanged (err %v)", err)
	}
}

func TestTPMRedownloadsWhenHeadChanges(t *testing.T) {
	e := newTPMEnv(t, "tmux-sessions", false)
	e.load()
	// Stand in for the old release: anything but the real binary. Replace it
	// by rename, as install.sh does: the first load's daemon is running this
	// binary, and Linux refuses to write to a running executable (ETXTBSY).
	stale := e.managedBin() + ".stale"
	if err := os.WriteFile(stale, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(stale, e.managedBin()); err != nil {
		t.Fatal(err)
	}
	e.commit("tpm update")
	e.srv.Restart()
	e.load()
	e.requireBound(e.managedBin())
	want, _ := os.ReadFile(binPath)
	if got, _ := os.ReadFile(e.managedBin()); string(got) != string(want) {
		t.Error("binary was not re-downloaded after HEAD changed")
	}
	if got, _ := os.ReadFile(e.sourceFile()); strings.TrimSpace(string(got)) != e.head() {
		t.Errorf(".source = %q, want new HEAD %s", got, e.head())
	}
}

func TestTPMDownloadFailureWithNoBinary(t *testing.T) {
	e := newTPMEnv(t, "tmux-sessions", false)
	if err := os.RemoveAll(e.release); err != nil {
		t.Fatal(err)
	}
	e.srv.NewSession("tpm", e.plugin, 80, 24)
	client := e.srv.AttachControl("tpm")
	out := e.load()
	if !strings.Contains(out, "tmux-sessions: download failed") {
		msgs := e.srv.Run("show-messages", "-t", client)
		if !strings.Contains(msgs, "tmux-sessions: download failed") {
			t.Errorf("no download error shown; run-shell output %q, messages %q", out, msgs)
		}
	}
	if _, err := os.Stat(e.sourceFile()); err == nil {
		t.Error(".source written although the download failed")
	}
	if got := e.restored(); got != "" {
		t.Errorf("boot ran without a binary: @tmux-sessions-restored = %q", got)
	}
	e.srv.Run("list-sessions") // server must still answer
}

func TestTPMKeepsOlderBinaryWhenUpdateFails(t *testing.T) {
	e := newTPMEnv(t, "tmux-sessions", false)
	e.load()
	e.commit("tpm update")
	if err := os.RemoveAll(e.release); err != nil {
		t.Fatal(err)
	}
	e.srv.Restart()
	e.load()
	e.requireBound(e.managedBin())
	if got, _ := os.ReadFile(e.sourceFile()); strings.TrimSpace(string(got)) == e.head() {
		t.Error(".source advanced although the update failed")
	}
}

func TestTPMPluginDirWithSpace(t *testing.T) {
	e := newTPMEnv(t, "my plugins "+"tmux-sessions", false)
	e.load()
	e.requireBound(e.managedBin())
}
