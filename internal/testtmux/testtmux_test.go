package testtmux

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
)

func TestNormalizeLayout(t *testing.T) {
	for _, tt := range []struct{ a, b string }{
		{"b25d,157x43,0,0,1", "c3a1,157x43,0,0,7"},
		{"5e0a,200x50,0,0{100x50,0,0,1,99x50,101,0,2}", "ffff,200x50,0,0{100x50,0,0,8,99x50,101,0,9}"},
		{`{"V":2,"L":{"t":"h","w":159,"h":48,"x":0,"y":0,"c":[{"t":"p","w":79,"h":48,"x":0,"y":0,"l":0,"i":0,"I":"%0"},{"t":"p","w":79,"h":48,"x":80,"y":0,"a":true,"i":1,"I":"%2"}]}}`,
			`{"V":2,"L":{"t":"h","w":159,"h":48,"x":0,"y":0,"c":[{"t":"p","w":79,"h":48,"x":0,"y":0,"l":0,"i":0,"I":"%5"},{"t":"p","w":79,"h":48,"x":80,"y":0,"a":true,"i":1,"I":"%6"}]}}`},
	} {
		if NormalizeLayout(tt.a) != NormalizeLayout(tt.b) {
			t.Errorf("%q and %q should normalise equal: %q vs %q", tt.a, tt.b, NormalizeLayout(tt.a), NormalizeLayout(tt.b))
		}
	}
	for _, tt := range []struct{ name, a, b string }{
		{"geometry", "b25d,157x43,0,0,1", "b25d,157x44,0,0,1"},
		{"pane index", `{"V":2,"L":{"t":"p","w":9,"h":9,"x":0,"y":0,"i":0,"I":"%0"}}`, `{"V":2,"L":{"t":"p","w":9,"h":9,"x":0,"y":0,"i":1,"I":"%0"}}`},
		{"last pane", `{"V":2,"L":{"t":"p","w":9,"h":9,"x":0,"y":0,"l":0,"i":0,"I":"%0"}}`, `{"V":2,"L":{"t":"p","w":9,"h":9,"x":0,"y":0,"i":0,"I":"%0"}}`},
	} {
		if NormalizeLayout(tt.a) == NormalizeLayout(tt.b) {
			t.Errorf("%s: layouts that differ normalised equal: %q", tt.name, NormalizeLayout(tt.a))
		}
	}
}

func TestStartIsIsolatedAndKilled(t *testing.T) {
	s := Start(t)
	for _, kv := range s.Env {
		if strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") {
			t.Fatalf("env leaks %q", kv)
		}
	}
	socket := s.Display("#{socket_path}")
	if !strings.Contains(socket, s.Name) {
		t.Fatalf("socket %q is not the isolated one", socket)
	}
	if exit := s.Run("show-options", "-s", "-v", "exit-empty"); exit != "off" {
		t.Fatalf("exit-empty = %q", exit)
	}
	s.Kill()
	if _, err := s.Client.Run(context.Background(), "list-sessions"); err == nil {
		t.Fatal("server still running after Kill")
	}
	if _, err := os.Stat(socket); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("socket file left behind: %v", err)
	}
}
