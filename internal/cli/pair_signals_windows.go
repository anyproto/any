//go:build windows

package cli

import (
	"io"
	"os"
	"syscall"
)

func pairSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}

func ignoreBrokenPipe() {}

// isNullDeviceWriter is always false: os.SameFile cannot tell NUL from a pipe or a console.
func isNullDeviceWriter(io.Writer) bool { return false }
