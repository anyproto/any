//go:build windows

package e2e

import (
	"os"
	"testing"
)

var pairHangupSignal os.Signal = os.Interrupt

func (e *pairEnv) runCLIDefaultHangup(t *testing.T, p *peer, controlTok string, args ...string) *pairCLIProc {
	t.Helper()
	return e.runCLI(t, p, controlTok, args...)
}

func makePairAddrFIFO(*testing.T, string) (func(), bool) {
	return nil, false
}
