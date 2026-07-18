package main

import (
	"fmt"
	"os"

	"github.com/suprbdev/noty/internal/cli"
)

// version is stamped at build time via -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := cli.Run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "noty: %v\n", err)
		os.Exit(1)
	}
}
