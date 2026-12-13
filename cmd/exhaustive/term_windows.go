//go:build windows

package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// enableTerminalColors switches the windows console into vt processing mode so ansi colors render
func enableTerminalColors() {
	for _, f := range []*os.File{os.Stderr, os.Stdout} {
		h := windows.Handle(f.Fd())
		var mode uint32
		if err := windows.GetConsoleMode(h, &mode); err != nil {
			continue
		}
		windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING)
	}
}

// isInteractive reports whether standard input is attached to a console rather than a pipe or a file
func isInteractive() bool {
	var mode uint32
	return windows.GetConsoleMode(windows.Handle(os.Stdin.Fd()), &mode) == nil
}
