// Command tmux-sessions saves tmux sessions and restores them after tmux
// restarts. It replaces tmux-resurrect and tmux-continuum.
//
// Each subcommand lives in its own file; the commands table below lists
// them.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/sixlive/tmux-sessions/internal/config"
	"github.com/sixlive/tmux-sessions/internal/snapshot"
	"github.com/sixlive/tmux-sessions/internal/tmux"
)

// Exit codes.
const (
	exitOK      = 0
	exitRuntime = 1
	exitUsage   = 2
)

// action runs a command with its positional arguments.
type action func(ctx context.Context, e *env, args []string) error

type command struct {
	name    string
	usage   string // arguments and flags after the command name
	summary string
	// define registers the command's own flags and returns its action.
	define func(fs *flag.FlagSet) action
}

// noFlags is define for commands without flags of their own.
func noFlags(act action) func(*flag.FlagSet) action {
	return func(*flag.FlagSet) action { return act }
}

// commands lists every subcommand, sorted by name.
var commands = []command{
	{
		name:    "boot",
		summary: "restore on server start and start the auto-save daemon (run from tmux.conf)",
		define:  noFlags(runBoot),
	},
	{
		name:    "daemon",
		summary: "run periodic auto-saves for one server (started by boot)",
		define:  noFlags(runDaemon),
	},
	{
		name:    "list",
		usage:   "[--dir D]",
		summary: "list saved snapshots, newest first",
		define:  noFlags(runList),
	},
	{
		name:    "restore",
		usage:   "[FILE] [--latest] [--dir D] [--notify]",
		summary: "restore sessions from a snapshot (default: the last state of the previous server)",
		define: func(fs *flag.FlagSet) action {
			latest := fs.Bool("latest", false, "restore the newest snapshot, even one from the running server")
			return func(ctx context.Context, e *env, args []string) error { return runRestore(ctx, e, args, *latest) }
		},
	},
	{
		name:    "save",
		usage:   "[--dir D] [--notify]",
		summary: "save the tmux server's sessions to a snapshot",
		define:  noFlags(runSave),
	},
	{
		name:    "status",
		summary: "show server, daemon, config and last save",
		define:  noFlags(runStatus),
	},
	{
		name:    "version",
		summary: "print the version",
		define:  noFlags(runVersion),
	},
}

func findCommand(name string) (command, bool) {
	i := slices.IndexFunc(commands, func(c command) bool { return c.name == name })
	if i < 0 {
		return command{}, false
	}
	return commands[i], true
}

// usageError makes run exit with status 2.
type usageError struct{ err error }

func (u usageError) Error() string { return u.err.Error() }
func (u usageError) Unwrap() error { return u.err }

func usagef(format string, args ...any) error { return usageError{fmt.Errorf(format, args...)} }

// noArgs is the usage error for a command given arguments it does not take.
func noArgs(name string, args []string) error {
	if len(args) != 0 {
		return usagef("%s takes no arguments", name)
	}
	return nil
}

// env carries global flags and lazily built dependencies.
type env struct {
	stdout, stderr io.Writer
	getenv         func(string) string

	socketName string
	socketPath string
	configPath string
	dir        string
	notify     bool

	cfg *config.Config
}

func (e *env) addGlobalFlags(fs *flag.FlagSet) {
	fs.StringVar(&e.socketName, "socket-name", e.socketName, "tmux socket name (tmux -L)")
	fs.StringVar(&e.socketPath, "socket-path", e.socketPath, "tmux socket path (tmux -S)")
	fs.StringVar(&e.configPath, "config", e.configPath, "config file (default $XDG_CONFIG_HOME/tmux-sessions/config.toml)")
	fs.StringVar(&e.dir, "dir", e.dir, "snapshot directory (overrides config)")
	fs.BoolVar(&e.notify, "notify", e.notify, "show a message in tmux when done")
}

func (e *env) configEnv() (config.Env, error) {
	if home := e.getenv("HOME"); home != "" {
		return config.Env{Getenv: e.getenv, Home: home}, nil
	}
	ce, err := config.OSEnv()
	if err != nil {
		return config.Env{}, err
	}
	ce.Getenv = e.getenv
	return ce, nil
}

// config loads the config once, applying --dir.
func (e *env) config() (config.Config, error) {
	if e.cfg != nil {
		return *e.cfg, nil
	}
	ce, err := e.configEnv()
	if err != nil {
		return config.Config{}, err
	}
	cfg, err := config.Load(e.configPath, ce)
	if err != nil {
		return config.Config{}, err
	}
	if e.dir != "" {
		cfg.Dir = config.ExpandHome(e.dir, ce.Home)
	}
	e.cfg = &cfg
	return cfg, nil
}

// configFile names the config file in use, for status.
func (e *env) configFile() string {
	if e.configPath != "" {
		return e.configPath
	}
	ce, err := e.configEnv()
	if err != nil {
		return "?"
	}
	return config.DefaultPath(ce)
}

func (e *env) client() *tmux.Client {
	return tmux.Resolve(e.socketName, e.socketPath, e.getenv)
}

func (e *env) store() (*snapshot.Store, error) {
	cfg, err := e.config()
	if err != nil {
		return nil, err
	}
	return &snapshot.Store{Dir: cfg.Dir}, nil
}

// notifyf shows msg on the tmux server when --notify was given. Failure to
// notify is not worth failing the command over.
func (e *env) notifyf(ctx context.Context, c *tmux.Client, format string, args ...any) {
	if !e.notify {
		return
	}
	msg := "tmux-sessions: " + fmt.Sprintf(format, args...)
	if _, err := c.Run(ctx, "display-message", tmux.EscapeFormat(msg)); err != nil {
		fmt.Fprintf(e.stderr, "warning: notify: %v\n", err)
	}
}

func (e *env) printf(format string, args ...any) { fmt.Fprintf(e.stdout, format, args...) }

func (e *env) warnf(format string, args ...any) {
	fmt.Fprintf(e.stderr, "warning: "+format+"\n", args...)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, os.Getenv)
	stop()
	os.Exit(code)
}

// run is main without process globals, for tests. Cancelling ctx stops the
// command at its next tmux or ps call (the daemon at once).
func run(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	e := &env{stdout: stdout, stderr: stderr, getenv: getenv}

	global := flag.NewFlagSet("tmux-sessions", flag.ContinueOnError)
	global.SetOutput(stderr)
	global.Usage = func() { printUsage(stderr) }
	e.addGlobalFlags(global)
	if err := global.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	rest := global.Args()
	if len(rest) == 0 {
		printUsage(stderr)
		return exitUsage
	}
	if rest[0] == "help" {
		printUsage(stdout)
		return exitOK
	}
	cmd, ok := findCommand(rest[0])
	if !ok {
		fmt.Fprintf(stderr, "tmux-sessions: unknown command %q\n", rest[0])
		printUsage(stderr)
		return exitUsage
	}

	fs := flag.NewFlagSet(cmd.name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: tmux-sessions %s %s\n\n%s\n\nflags:\n", cmd.name, cmd.usage, cmd.summary)
		fs.PrintDefaults()
	}
	e.addGlobalFlags(fs)
	act := cmd.define(fs)
	if err := fs.Parse(interleave(fs, rest[1:])); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if e.socketName != "" && e.socketPath != "" {
		fmt.Fprintln(stderr, "tmux-sessions: --socket-name and --socket-path are mutually exclusive")
		return exitUsage
	}

	if err := act(ctx, e, fs.Args()); err != nil {
		fmt.Fprintf(stderr, "tmux-sessions %s: %v\n", cmd.name, err)
		if _, ok := errors.AsType[usageError](err); ok {
			return exitUsage
		}
		return exitRuntime
	}
	return exitOK
}

// interleave moves flags after positional arguments to the front, so
// `restore FILE --latest` parses like `restore --latest FILE`. "--" ends
// flag parsing as usual.
func interleave(fs *flag.FlagSet, args []string) []string {
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			positional = append(positional, a)
			continue
		}
		flags = append(flags, a)
		name := strings.TrimLeft(a, "-")
		if strings.Contains(name, "=") {
			continue
		}
		if f := fs.Lookup(name); f != nil && !isBoolFlag(f) && i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	return append(append(flags, "--"), positional...)
}

func isBoolFlag(f *flag.Flag) bool {
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: tmux-sessions [global flags] <command> [args]")
	fmt.Fprintln(w, "\ncommands:")
	for _, c := range commands {
		fmt.Fprintf(w, "  %-8s %s\n", c.name, c.summary)
	}
	fmt.Fprintln(w, "\nglobal flags: --socket-name NAME, --socket-path PATH, --config FILE, --dir DIR, --notify")
}
