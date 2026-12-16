package main

import (
	"os"

	"github.com/stackitcloud/external-dns-stackit-webhook/cmd/webhook/cmd"
)

var (
	// Version is set at build time via ldflags.
	Version = "dev"
	// Gitsha is set at build time via ldflags.
	Gitsha = "unknown"
)

func main() {
	cmd.SetVersionInfo(Version, Gitsha)
	if err := cmd.Execute(); err != nil {
		os.Exit(1)
	}
}
