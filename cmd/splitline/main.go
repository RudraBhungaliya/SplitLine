// Command splitline is a Layer-7 reverse proxy that shadows live traffic and
// diffs the responses.
package main

import (
	"fmt"
	"os"
)

func main() {
	if err := newRootCmd().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "splitline:", err)
		os.Exit(1)
	}
}
