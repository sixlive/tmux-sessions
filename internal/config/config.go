// Package config loads tmux-sessions' TOML configuration.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Config is the whole configuration. Load fills defaults for missing keys.
type Config struct {
	Dir          string   `toml:"dir"`
	AutoSave     bool     `toml:"auto_save"`
	AutoRestore  bool     `toml:"auto_restore"`
	SaveInterval Duration `toml:"save_interval"`
	BootWindow   Duration `toml:"boot_window"`
	KeepDays     int      `toml:"keep_days"`
	KeepMin      int      `toml:"keep_min"`

	Claude   Claude   `toml:"claude"`
	Nvim     Nvim     `toml:"nvim"`
	Commands Commands `toml:"commands"`
}

// Claude configures restoring Claude Code panes with --resume.
type Claude struct {
	Enabled     bool     `toml:"enabled"`
	SessionsDir string   `toml:"sessions_dir"`
	ExtraArgs   []string `toml:"extra_args"`
}

// Nvim configures restoring nvim/vim panes.
type Nvim struct {
	Enabled  bool   `toml:"enabled"`
	Strategy string `toml:"strategy"` // "session" or "args"
}

// Commands configures restoring allowlisted command lines.
type Commands struct {
	Enabled bool     `toml:"enabled"`
	Allow   []string `toml:"allow"`
}

// Nvim strategies.
const (
	NvimSession = "session"
	NvimArgs    = "args"
)

// Duration is a time.Duration written as a Go duration string ("15m").
type Duration struct{ time.Duration }

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

// MarshalText implements encoding.TextMarshaler.
func (d Duration) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

// Env abstracts the environment lookups config needs, for tests.
type Env struct {
	Getenv func(string) string
	Home   string
}

// OSEnv reads the real process environment.
func OSEnv() (Env, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Env{}, fmt.Errorf("home directory: %w", err)
	}
	return Env{Getenv: os.Getenv, Home: home}, nil
}

// Default returns the configuration used when no file exists.
func Default(env Env) Config {
	return Config{
		Dir:          defaultDir(env),
		AutoSave:     true,
		AutoRestore:  true,
		SaveInterval: Duration{15 * time.Minute},
		BootWindow:   Duration{10 * time.Second},
		KeepDays:     30,
		KeepMin:      10,
		Claude: Claude{
			SessionsDir: filepath.Join(env.Home, ".claude", "sessions"),
			ExtraArgs:   []string{},
		},
		Nvim:     Nvim{Strategy: NvimSession},
		Commands: Commands{Allow: []string{}},
	}
}

func defaultDir(env Env) string {
	if x := env.Getenv("XDG_DATA_HOME"); x != "" {
		return filepath.Join(x, "tmux-sessions")
	}
	return filepath.Join(env.Home, ".local", "share", "tmux-sessions")
}

// DefaultPath is $XDG_CONFIG_HOME/tmux-sessions/config.toml, falling back to
// ~/.config.
func DefaultPath(env Env) string {
	if x := env.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "tmux-sessions", "config.toml")
	}
	return filepath.Join(env.Home, ".config", "tmux-sessions", "config.toml")
}

// Load reads path. When path is "" the default path is used and a missing
// file means all defaults; an explicitly named file must exist.
func Load(path string, env Env) (Config, error) {
	explicit := path != ""
	if !explicit {
		path = DefaultPath(env)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !explicit && errors.Is(err, fs.ErrNotExist) {
			return Default(env), nil
		}
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	cfg, err := Parse(string(data), env)
	if err != nil {
		return Config{}, fmt.Errorf("config %s: %w", path, err)
	}
	return cfg, nil
}

// Parse decodes TOML on top of the defaults, rejects unknown keys, expands
// ~ in paths and validates values.
func Parse(data string, env Env) (Config, error) {
	cfg := Default(env)
	md, err := toml.Decode(data, &cfg)
	if err != nil {
		return Config{}, err
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, len(undecoded))
		for i, k := range undecoded {
			keys[i] = k.String()
		}
		return Config{}, fmt.Errorf("unknown key %s", strings.Join(keys, ", "))
	}
	cfg.Dir = ExpandHome(cfg.Dir, env.Home)
	cfg.Claude.SessionsDir = ExpandHome(cfg.Claude.SessionsDir, env.Home)
	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) validate() error {
	switch {
	case c.Dir == "":
		return errors.New("dir must not be empty")
	case c.SaveInterval.Duration <= 0:
		return errors.New("save_interval must be positive")
	case c.BootWindow.Duration < 0:
		return errors.New("boot_window must not be negative")
	case c.KeepDays < 0:
		return errors.New("keep_days must not be negative")
	case c.KeepMin < 1:
		return errors.New("keep_min must be at least 1")
	case c.Nvim.Strategy != NvimSession && c.Nvim.Strategy != NvimArgs:
		return fmt.Errorf("nvim.strategy must be %q or %q, got %q", NvimSession, NvimArgs, c.Nvim.Strategy)
	}
	return nil
}

// ExpandHome replaces a leading "~" or "~/" with home.
func ExpandHome(path, home string) string {
	if path == "~" {
		return home
	}
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(home, path[2:])
	}
	return path
}
