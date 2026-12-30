//go:build !windows

package cli

import (
	"os"
	"os/signal"
	"syscall"
)

func pairSignals() []os.Signal {
	candidates := []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT}
	out := make([]os.Signal, 0, len(candidates))
	for _, sig := range candidates {
		if !signal.Ignored(sig) {
			out = append(out, sig)
		}
	}
	return out
}

func ignoreBrokenPipe() {
	signal.Ignore(syscall.SIGPIPE)
}
