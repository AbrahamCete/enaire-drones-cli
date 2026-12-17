//go:build unix

package main

import (
	"os/signal"
	"syscall"
)

// ignoreSIGPIPE ensures writing to a closed stdout/stderr pipe returns EPIPE
// so CLI and MCP hit their documented write-error exit path instead of signal 13 (M07).
func ignoreSIGPIPE() {
	signal.Ignore(syscall.SIGPIPE)
}
