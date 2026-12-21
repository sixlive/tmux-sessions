package tmux

import (
	"errors"
	"reflect"
	"slices"
	"testing"
)

func TestParseRecords(t *testing.T) {
	tests := []struct {
		name string
		out  string
		n    int
		want [][]string
	}{
		{"empty output", "", 3, nil},
		{"one record", "a\x1fb\x1fc\n", 3, [][]string{{"a", "b", "c"}}},
		{"no trailing newline", "a\x1fb", 2, [][]string{{"a", "b"}}},
		{"empty middle field", "%1\x1f\x1f/tmp\n", 3, [][]string{{"%1", "", "/tmp"}}},
		{"all empty fields", "\x1f\x1f\n", 3, [][]string{{"", "", ""}}},
		{"single empty field record", "\n", 1, [][]string{{""}}},
		{"fields keep spaces and tabs", " a b\x1f\tc\n", 2, [][]string{{" a b", "\tc"}}},
		{"many records", "1\x1fx\n2\x1f\n", 2, [][]string{{"1", "x"}, {"2", ""}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseRecords(tt.out, tt.n)
			if err != nil {
				t.Fatalf("ParseRecords: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseRecordsRejectsWrongFieldCount(t *testing.T) {
	for _, out := range []string{
		"a\x1fb\n",              // too few
		"a\x1fb\x1fc\x1fd\n",    // too many
		"a\x1fb\x1fc\na\x1fb\n", // second record short
		"a\tb\tc\n",             // wrong separator
	} {
		_, err := ParseRecords(out, 3)
		if !errors.Is(err, ErrFieldCount) {
			t.Errorf("ParseRecords(%q) err = %v, want ErrFieldCount", out, err)
		}
	}
}

func TestResolve(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	inside := env(map[string]string{"TMUX": "/tmp/tmux-501/work,123,4"})
	for _, tt := range []struct {
		name, socketName, socketPath string
		getenv                       func(string) string
		want                         Client
	}{
		{"from $TMUX", "", "", inside, Client{SocketPath: "/tmp/tmux-501/work"}},
		{"name beats $TMUX", "mine", "", inside, Client{SocketName: "mine"}},
		{"path beats $TMUX", "", "/x/sock", inside, Client{SocketPath: "/x/sock"}},
		{"default server", "", "", env(nil), Client{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := Resolve(tt.socketName, tt.socketPath, tt.getenv); !reflect.DeepEqual(*got, tt.want) {
				t.Fatalf("got %+v, want %+v", *got, tt.want)
			}
		})
	}
}

func TestSplitRecordsKeepsGoodRecords(t *testing.T) {
	out := "a\x1fb\x1fc\nbroken\x1fpart\nrest\x1fx\x1fy\x1fz\nd\x1f\x1ff\n"
	recs, bad := SplitRecords(out, 3)
	if want := [][]string{{"a", "b", "c"}, {"d", "", "f"}}; !reflect.DeepEqual(recs, want) {
		t.Errorf("records %q, want %q", recs, want)
	}
	if want := []string{"broken\x1fpart", "rest\x1fx\x1fy\x1fz"}; !slices.Equal(bad, want) {
		t.Errorf("malformed %q, want %q", bad, want)
	}
}

func TestArgs(t *testing.T) {
	c := &Client{SocketName: "n", ConfigFile: "/dev/null"}
	got := c.Args("list-sessions")
	want := []string{"-u", "-L", "n", "-f", "/dev/null", "list-sessions"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
	c = &Client{SocketPath: "/s"}
	if got := c.Args("x"); !slices.Equal(got, []string{"-u", "-S", "/s", "x"}) {
		t.Fatalf("got %q", got)
	}
}

func TestCleanEnv(t *testing.T) {
	got := CleanEnv([]string{"HOME=/h", "TMUX=/s,1,2", "TMUX_PANE=%1", "TMUX_TMPDIR=/t"})
	want := []string{"HOME=/h", "TMUX_TMPDIR=/t"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestIsNoServer(t *testing.T) {
	if !IsNoServer(&Error{Stderr: "no server running on /tmp/tmux-501/x"}) {
		t.Error("no server running")
	}
	if !IsNoServer(&Error{Stderr: "error connecting to /tmp/x (No such file or directory)"}) {
		t.Error("error connecting")
	}
	if IsNoServer(&Error{Stderr: "can't find session: x"}) {
		t.Error("other error")
	}
	if IsNoServer(errors.New("no server running")) {
		t.Error("non-tmux error")
	}
}

func TestLayoutSize(t *testing.T) {
	tests := []struct {
		layout string
		w, h   int
	}{
		{"b25d,157x43,0,0,1", 157, 43},
		{"5e0a,200x50,0,0{100x50,0,0,1,99x50,101,0,2}", 200, 50},
		{`{"V":2,"L":{"t":"h","w":159,"h":48,"x":0,"y":0,"c":[{"t":"p","w":79,"h":48,"x":0,"y":0,"i":0,"I":"%0"}]}}`, 159, 48},
	}
	for _, tt := range tests {
		w, h, err := LayoutSize(tt.layout)
		if err != nil || w != tt.w || h != tt.h {
			t.Errorf("LayoutSize(%q) = %d,%d,%v want %d,%d", tt.layout, w, h, err, tt.w, tt.h)
		}
	}
	for _, bad := range []string{"", "abc", "b25d,x43,0,0,1", "b25d,0x43,0,0,1", `{"V":2}`, `{bad`} {
		if _, _, err := LayoutSize(bad); err == nil {
			t.Errorf("LayoutSize(%q): want error", bad)
		}
	}
}
