package main

import (
	"strings"
	"testing"
)

func TestChecksUpdates(t *testing.T) {
	for args, want := range map[string]bool{
		"":                        true, // help
		"--version":               true,
		"get clusters":            true,
		"create cluster a":        true,
		"no-such-command":         true,
		"serve":                   false,
		"serve --listen :6443":    false,
		"completion zsh":          false,
		"__complete get cl":       false,
		"__completeNoDesc get cl": false,
	} {
		if got := checksUpdates(rootCmd(), strings.Fields(args)); got != want {
			t.Errorf("kwoi %s: %v, want %v", args, got, want)
		}
	}
}
