//go:build windows

package e2e

import (
	"os"
	"os/exec"
	"testing"

	"github.com/anyproto/any/internal/client"
)

var pairHangupSignal os.Signal = os.Interrupt

func stopPairServerProcess(cmd *exec.Cmd) {
	_ = cmd.Process.Kill()
}

func (e *pairEnv) runCLIDefaultHangup(t *testing.T, p *peer, controlTok string, args ...string) *pairCLIProc {
	t.Helper()
	return e.runCLI(t, p, controlTok, args...)
}

func makePairAddrFIFO(*testing.T, string) (func(), bool) {
	return nil, false
}

func runPairUnixE2ESubtests(*testing.T, *pairEnv, *peer, *client.Client, string) {}
