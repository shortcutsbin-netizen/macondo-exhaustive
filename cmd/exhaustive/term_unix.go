//go:build !windows

package main

import (
	"os"
)

// enableTerminalColors is a no-op on platforms whose terminals natively handle ansi colors
func enableTerminalColors() {
}

// isInteractive reports whether standard input is attached to a terminal rather than a pipe or a file
func isInteractive() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}
