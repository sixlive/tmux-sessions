package restore

import "testing"

func TestLooksAutoCreated(t *testing.T) {
	tests := []struct {
		name           string
		windows, panes int
		command        string
		want           bool
	}{
		{"0", 1, 1, "zsh", true},
		{"12", 1, 1, "bash", true},
		{"3", 1, 1, "-zsh", true},
		{"0", 1, 1, "fish", true},
		{"0", 1, 1, "sh", true},
		{"0", 1, 1, "dash", true},
		{"work", 1, 1, "zsh", false},
		{"0a", 1, 1, "zsh", false},
		{"", 1, 1, "zsh", false},
		{"0", 2, 1, "zsh", false},
		{"0", 1, 2, "zsh", false},
		{"0", 1, 1, "nvim", false},
		{"0", 1, 1, "claude", false},
		{"0", 1, 1, "", false},
	}
	for _, tt := range tests {
		if got := looksAutoCreated(tt.name, tt.windows, tt.panes, tt.command); got != tt.want {
			t.Errorf("looksAutoCreated(%q, %d, %d, %q) = %v, want %v", tt.name, tt.windows, tt.panes, tt.command, got, tt.want)
		}
	}
}
