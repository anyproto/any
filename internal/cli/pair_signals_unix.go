//go:build !windows

package cli

import (
	"io"
	"os"
	"os/signal"
	"runtime"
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
	ni, nerr := os.Stat(os.DevNull)
	return isNullDeviceInfo(fi, ni, nerr)
}

func isNullDeviceInfo(fi, ni os.FileInfo, nerr error) bool {
	const charDev = os.ModeDevice | os.ModeCharDevice
	if fi == nil || fi.Mode()&charDev != charDev {
		return false
	}
	if nerr == nil && ni != nil && ni.Mode()&charDev == charDev {
		if os.SameFile(fi, ni) {
			return true
		}
		fs, ok1 := fi.Sys().(*syscall.Stat_t)
		ns, ok2 := ni.Sys().(*syscall.Stat_t)
		return ok1 && ok2 && fs.Rdev != 0 && uint64(fs.Rdev) == uint64(ns.Rdev)
	}
	fs, ok := fi.Sys().(*syscall.Stat_t)
	return ok && isPlatformNullRdev(uint64(fs.Rdev))
}

func isPlatformNullRdev(rdev uint64) bool {
	switch runtime.GOOS {
	case "linux":
		return rdev == 0x0103 // major 1, minor 3
	case "darwin":
		return rdev == (3<<24)|2 // major 3, minor 2
	default:
		return false
	}
}
