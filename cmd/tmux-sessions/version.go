package main

import (
	"context"
	"runtime/debug"
)

// version is set at build time with -ldflags "-X main.version=v1.2.3".
var version = "dev"

func runVersion(_ context.Context, e *env, args []string) error {
	if err := noArgs("version", args); err != nil {
		return err
	}
	e.printf("tmux-sessions %s\n", buildVersion())
	return nil
}

// buildVersion prefers the linker-set version, then the module version
// recorded by `go install ...@version`.
func buildVersion() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return version
}
