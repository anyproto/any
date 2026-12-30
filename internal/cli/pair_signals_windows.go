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

func wrapPairStdout(w io.Writer) io.Writer { return w }
