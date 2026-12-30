//go:build windows

package e2e

import "os"

var pairHangupSignal os.Signal = os.Interrupt
