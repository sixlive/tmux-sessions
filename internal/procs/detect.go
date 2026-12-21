package procs

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sixlive/tmux-sessions/internal/config"
	"github.com/sixlive/tmux-sessions/internal/snapshot"
)

// interpreters run a script named by their first argument. For them the
// allowlist also sees the script's command line (`php composer dev` ->
// `composer dev`).
var interpreters = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "env": true,
	"php": true, "python": true, "python3": true, "node": true, "ruby": true, "perl": true,
}

// newDetector builds a detector; ps returns the output of `ps -o psFormat`
// and is only called when some strategy is enabled. Tests feed a fake one.
func newDetector(cfg config.Config, ps func() (string, error)) (Detector, error) {
	if !cfg.Claude.Enabled && !cfg.Nvim.Enabled && !cfg.Commands.Enabled {
		return Noop{}, nil
	}
	out, err := ps()
	if err != nil {
		return nil, err
	}
	return &detector{cfg: cfg, table: parseTable(out)}, nil
}

type detector struct {
	cfg   config.Config
	table *Table
}

// Detect implements Detector. Strategies run claude, nvim, command; the
// first match wins.
func (d *detector) Detect(p Pane) *snapshot.Restore {
	if d.cfg.Claude.Enabled {
		if r := d.claude(p.PID); r != nil {
			return r
		}
	}
	fg, ok := d.table.foreground(p.PID)
	if !ok {
		return nil
	}
	if d.cfg.Nvim.Enabled {
		if r := d.nvim(fg.Argv, p.CWD); r != nil {
			return r
		}
	}
	if d.cfg.Commands.Enabled {
		return d.command(fg.Argv)
	}
	return nil
}

// claude looks at the pane's own process as well as its descendants: tools
// like hive start claude as the pane command with no shell in between. A
// process counts when its argv[0] is claude and <sessions_dir>/<pid>.json
// names the same pid, so a stale file left for a reused pid never matches.
func (d *detector) claude(panePID int) *snapshot.Restore {
	for _, pid := range slices.Concat([]int{panePID}, d.table.descendants(panePID)) {
		argv := d.table.procs[pid].Argv
		if len(argv) == 0 || path.Base(argv[0]) != "claude" {
			continue
		}
		if id := d.claudeSession(pid); id != "" {
			argv := slices.Concat([]string{"claude", "--resume", id}, d.cfg.Claude.ExtraArgs)
			return &snapshot.Restore{Kind: snapshot.KindClaude, Argv: argv, SessionID: id}
		}
	}
	return nil
}

// claudeSession returns the session id Claude Code recorded for pid, or ""
// when there is no usable record (which is normal, so it is not logged).
func (d *detector) claudeSession(pid int) string {
	data, err := os.ReadFile(filepath.Join(d.cfg.Claude.SessionsDir, strconv.Itoa(pid)+".json"))
	if err != nil {
		return ""
	}
	var s struct {
		PID       int    `json:"pid"`
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(data, &s) != nil || s.PID != pid {
		return ""
	}
	return s.SessionID
}

func (d *detector) nvim(argv []string, cwd string) *snapshot.Restore {
	if b := path.Base(argv[0]); b != "nvim" && b != "vim" {
		return nil
	}
	out := slices.Clone(argv)
	if d.cfg.Nvim.Strategy != config.NvimArgs && !slices.Contains(argv, "-S") && cwd != "" {
		if _, err := os.Stat(filepath.Join(cwd, "Session.vim")); err == nil {
			out = []string{"nvim", "-S"}
		}
	}
	return &snapshot.Restore{Kind: snapshot.KindNvim, Argv: out}
}

// command matches the foreground program against the allowlist and
// restores the candidate command line that matched.
func (d *detector) command(argv []string) *snapshot.Restore {
	for _, cand := range commandCandidates(argv) {
		line := strings.Join(cand, " ")
		for _, entry := range d.cfg.Commands.Allow {
			if allowMatches(entry, line) {
				return &snapshot.Restore{Kind: snapshot.KindCommand, Argv: cand}
			}
		}
	}
	return nil
}

// commandCandidates returns the command lines the allowlist is checked
// against: argv with argv[0] reduced to its base name (`/usr/bin/ssh host`
// -> `ssh host`), and for an interpreter running a script, the script's
// command line (`php /opt/homebrew/bin/composer dev` -> `composer dev`).
func commandCandidates(argv []string) [][]string {
	base := path.Base(argv[0])
	cands := [][]string{slices.Concat([]string{base}, argv[1:])}
	if interpreters[base] && len(argv) > 1 && !strings.HasPrefix(argv[1], "-") {
		cands = append(cands, slices.Concat([]string{path.Base(argv[1])}, argv[2:]))
	}
	return cands
}

// allowMatches reports whether an allowlist entry matches line: exactly,
// or as a prefix when the entry ends in "*".
func allowMatches(entry, line string) bool {
	if prefix, ok := strings.CutSuffix(entry, "*"); ok {
		return strings.HasPrefix(line, prefix)
	}
	return line == entry
}
