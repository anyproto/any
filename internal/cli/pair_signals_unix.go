//go:build !windows

package cli

import (
	"io"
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

// isNullDeviceWriter reports whether w discards output: /dev/null, or a stdout
// closed at exec (>&-), which Go's runtime reopens as /dev/null.
func isNullDeviceWriter(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && isNullDeviceFile(f)
}

func isNullDeviceFile(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	ni, err := os.Stat(os.DevNull)
	return err == nil && os.SameFile(fi, ni)
}
