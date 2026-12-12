//go:build unix

package errkind

import (
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

func errnoName(e syscall.Errno) string {
	if n := unix.ErrnoName(e); n != "" {
		return n
	}
	return "errno_" + strconv.Itoa(int(e))
}
