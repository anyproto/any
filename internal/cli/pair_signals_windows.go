//go:build windows

package cli

import (
	"os"
	"syscall"
)

func pairSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}

func ignoreBrokenPipe() {}
