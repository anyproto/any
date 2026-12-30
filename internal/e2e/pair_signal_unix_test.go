//go:build !windows

package e2e

import (
	"os"
	"syscall"
)

var pairHangupSignal os.Signal = syscall.SIGHUP
