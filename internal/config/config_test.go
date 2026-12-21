package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func testEnv(vars map[string]string) Env {
	return Env{Getenv: func(k string) string { return vars[k] }, Home: "/home/u"}
}

func TestDefaults(t *testing.T) {
	cfg, err := Parse("", testEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		Dir:          "/home/u/.local/share/tmux-sessions",
		AutoSave:     true,
		AutoRestore:  true,
		SaveInterval: Duration{15 * time.Minute},
		BootWindow:   Duration{10 * time.Second},
		KeepDays:     30,
		KeepMin:      10,
		Claude:       Claude{Enabled: false, SessionsDir: "/home/u/.claude/sessions", ExtraArgs: []string{}},
		Nvim:         Nvim{Enabled: false, Strategy: "session"},
		Commands:     Commands{Enabled: false, Allow: []string{}},
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("defaults:\n got %+v\nwant %+v", cfg, want)
	}
}

func TestDefaultDirFollowsXDG(t *testing.T) {
	env := testEnv(map[string]string{"XDG_DATA_HOME": "/xdg/data", "XDG_CONFIG_HOME": "/xdg/cfg"})
	if got := Default(env).Dir; got != "/xdg/data/tmux-sessions" {
		t.Errorf("dir = %q", got)
	}
	if got := DefaultPath(env); got != "/xdg/cfg/tmux-sessions/config.toml" {
		t.Errorf("path = %q", got)
	}
	if got := DefaultPath(testEnv(nil)); got != "/home/u/.config/tmux-sessions/config.toml" {
		t.Errorf("fallback path = %q", got)
	}
}

func TestParseFullFile(t *testing.T) {
	cfg, err := Parse(`
dir = "~/saves"
auto_save = false
auto_restore = false
save_interval = "5m"
boot_window = "30s"
keep_days = 7
keep_min = 3

[claude]
enabled = true
sessions_dir = "~/cs"
extra_args = ["--dangerously-skip-permissions"]

[nvim]
enabled = true
strategy = "args"

[commands]
enabled = true
allow = ["composer dev", "ssh *"]
`, testEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		Dir:          "/home/u/saves",
		AutoSave:     false,
		AutoRestore:  false,
		SaveInterval: Duration{5 * time.Minute},
		BootWindow:   Duration{30 * time.Second},
		KeepDays:     7,
		KeepMin:      3,
		Claude:       Claude{Enabled: true, SessionsDir: "/home/u/cs", ExtraArgs: []string{"--dangerously-skip-permissions"}},
		Nvim:         Nvim{Enabled: true, Strategy: "args"},
		Commands:     Commands{Enabled: true, Allow: []string{"composer dev", "ssh *"}},
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("\n got %+v\nwant %+v", cfg, want)
	}
}

func TestUnknownKeysNamed(t *testing.T) {
	for _, tt := range []struct{ doc, key string }{
		{`autosave = true`, "autosave"},
		{"[nvim]\nstrategy = \"args\"\nbogus = 1", "nvim.bogus"},
		{"[extra]\nx = 1", "extra"},
	} {
		_, err := Parse(tt.doc, testEnv(nil))
		if err == nil || !strings.Contains(err.Error(), tt.key) {
			t.Errorf("Parse(%q) err = %v, want it to name %q", tt.doc, err, tt.key)
		}
	}
}

func TestInvalidValues(t *testing.T) {
	for _, doc := range []string{
		`save_interval = "soon"`,
		`save_interval = "0s"`,
		`boot_window = "-1s"`,
		`keep_days = -1`,
		`keep_min = 0`,
		`dir = ""`,
		"[nvim]\nstrategy = \"magic\"",
		`auto_save = "yes"`,
	} {
		if _, err := Parse(doc, testEnv(nil)); err == nil {
			t.Errorf("Parse(%q): want error", doc)
		}
	}
}

func TestExpandHome(t *testing.T) {
	for in, want := range map[string]string{
		"~":       "/h",
		"~/a/b":   "/h/a/b",
		"/abs":    "/abs",
		"~other/": "~other/",
		"rel/~/x": "rel/~/x",
	} {
		if got := ExpandHome(in, "/h"); got != want {
			t.Errorf("ExpandHome(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	env := Env{Getenv: func(k string) string {
		if k == "XDG_CONFIG_HOME" {
			return dir
		}
		return ""
	}, Home: "/home/u"}

	cfg, err := Load("", env)
	if err != nil {
		t.Fatalf("missing default file should mean defaults: %v", err)
	}
	if !reflect.DeepEqual(cfg, Default(env)) {
		t.Fatalf("got %+v", cfg)
	}

	if _, err := Load(filepath.Join(dir, "nope.toml"), env); err == nil {
		t.Fatal("explicit missing file: want error")
	}

	path := filepath.Join(dir, "tmux-sessions", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("keep_min = 4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load("", env)
	if err != nil || cfg.KeepMin != 4 {
		t.Fatalf("default path file not read: %+v %v", cfg, err)
	}

	if err := os.WriteFile(path, []byte("nope = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, env); err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("err = %v, want path and key named", err)
	}
}
