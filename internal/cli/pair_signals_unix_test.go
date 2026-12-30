//go:build !windows

package cli

import (
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPairCLI_SIGHUPCancelsSessionAndNonPairingStdinExitsOnSignal(t *testing.T) {
	t.Run("sighup_cancels_joiner", func(t *testing.T) {
		f := newFakePairServer()
		c := startPairCLIChild(t, startFakePairHTTP(t, f), "auth", "pair", "--no-qr")
		c.waitStderr(t, "Waiting for the other device")
		require.NoError(t, c.cmd.Process.Signal(syscall.SIGHUP))
		assert.Equal(t, 1, c.waitExit(t))
		assert.True(t, f.hasCall("DELETE /v1/auth/pair/p1"))
	})

	t.Run("non_pairing_stdin_command_exits_on_sigint", func(t *testing.T) {
		c := startPairCLIChild(t, "127.0.0.1:1", "auth", "login", "--mnemonic-stdin")
		time.Sleep(150 * time.Millisecond)
		require.NoError(t, c.cmd.Process.Signal(syscall.SIGINT))
		assert.NotEqual(t, 0, c.waitExit(t))
	})
}
