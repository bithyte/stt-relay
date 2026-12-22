//go:build ignore

// Unpack extracts an archive the way stt-relay install does:
//
//	go run scripts/unpack.go ARCHIVE DIR
package main

import (
	"fmt"
	"os"

	"github.com/bithyte/stt-relay/internal/fetch"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: go run scripts/unpack.go ARCHIVE DIR")
		os.Exit(2)
	}
	if err := fetch.Unpack(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
