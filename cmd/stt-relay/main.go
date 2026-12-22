// Command stt-relay installs a pinned speech-to-text engine and transcribes
// files with it, locally or through a remote stt-relay.
package main

import (
	"fmt"
	"io"
	"os"
)

// version is set at build time with -ldflags -X main.version=...
var version = "dev"

const usage = "usage: stt-relay --version\n"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "--version" {
		fmt.Fprintln(stdout, "stt-relay", version)
		return 0
	}
	fmt.Fprint(stderr, usage)
	return 2
}
