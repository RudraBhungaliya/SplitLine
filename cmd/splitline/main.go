// Command splitline is a Layer-7 reverse proxy that shadows live traffic and
// diffs the responses.
package main

import (
	"errors"
	"fmt"
	"os"
)

func main() {
	err := newRootCmd().Execute()
	if errors.Is(err, errRegression) {
		os.Exit(1)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "splitline:", err)
		os.Exit(2)
	}
}
