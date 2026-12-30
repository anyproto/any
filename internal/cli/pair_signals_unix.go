//go:build !windows

package cli

import (
	"io"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
)

// closedStdoutWriter fails writes with EBADF when Go's runtime checkfds
// replaced a closed stdout descriptor (>&-) with /dev/null (O_RDWR).
type closedStdoutWriter struct {
	name string
}

func (w closedStdoutWriter) Write([]byte) (int, error) {
	return 0, &os.PathError{Op: "write", Path: w.name, Err: syscall.EBADF}
}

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

// wrapPairStdout detects when stdout (fd 1) was closed at exec and replaced by
// Go's runtime checkfds with /dev/null opened O_RDWR, restoring EBADF on write
// while keeping explicit >/dev/null redirects (O_WRONLY) writable.
func wrapPairStdout(w io.Writer) io.Writer {
	f, ok := w.(*os.File)
	if !ok || f.Fd() != 1 || !isNullDeviceFile(f) {
		return w
	}
	fl, err := unix.FcntlInt(f.Fd(), unix.F_GETFL, 0)
	if err == nil && (fl&unix.O_ACCMODE) == unix.O_RDWR {
		return closedStdoutWriter{name: f.Name()}
	}
	return w
}
