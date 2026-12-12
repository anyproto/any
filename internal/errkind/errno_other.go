//go:build !unix

package errkind

import (
	"strconv"
	"syscall"
)

func errnoName(e syscall.Errno) string { return "errno_" + strconv.Itoa(int(e)) }
