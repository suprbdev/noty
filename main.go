package main

import (
	"fmt"
	"os"

	"github.com/suprbdev/noty/internal/cli"
)

// version is stamped at build time via -ldflags "-X main.version=...".
var version = "dev"

func main() {
	cli.Version = version
	if err := cli.Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "noty: %v\n", err)
		os.Exit(1)
	}
}
