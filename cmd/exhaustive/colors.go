package main

import "fmt"

const (
	codeOrange = "\x1b[38;5;208m"
	codeYellow = "\x1b[38;5;226m"
	codeRed    = "\x1b[38;5;196m"
	codeGreen  = "\x1b[38;5;46m"
	codeCyan   = "\x1b[38;5;51m"
	codePurple = "\x1b[38;5;93m"
	codeGray   = "\x1b[38;5;250m"
	codeWhite  = "\x1b[97m"
	codeReset  = "\x1b[0m"
)

var colorEnabled = true

// initColors turns on terminal color support, or disables all color codes when noColor is set
func initColors(noColor bool) {
	if noColor {
		colorEnabled = false
		return
	}
	enableTerminalColors()
}

// paint wraps text in the given ansi color when colors are enabled
func paint(code, text string) string {
	if !colorEnabled {
		return text
	}
	return code + text + codeReset
}

// logPrefix returns the standard log prefix colored for the message category
func logPrefix(code string) string {
	return paint(code, "[ exhaustive ]")
}

// flagValue renders a flag name and value pair for the startup banner
func flagValue(name string, value interface{}) string {
	return paint(codeGray, name+"=") + paint(codeWhite, fmt.Sprintf("%v", value))
}