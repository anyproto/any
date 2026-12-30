//go:build !windows

package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
)

// startPairCLIChildWithDefaultSignals resets SIGHUP and SIGQUIT to SIG_DFL
// before exec'ing the test helper so tests remain valid even when `go test`
// itself runs under a background runner that ignores SIGHUP.
func startPairCLIChildWithDefaultSignals(t *testing.T, addr string, wrapNohup bool, args ...string) *pairCLIChild {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 required to reset inherited signal dispositions")
	}
	script := "import os, signal, sys; signal.signal(signal.SIGHUP, signal.SIG_DFL); signal.signal(signal.SIGQUIT, signal.SIG_DFL); os.execvp(sys.argv[1], sys.argv[1:])"
	execArgs := []string{"-c", script}
	if wrapNohup {
		nohupBin, nErr := exec.LookPath("nohup")
		if nErr != nil {
			t.Skip("nohup not available")
		}
		execArgs = append(execArgs, nohupBin)
	}
	execArgs = append(execArgs, os.Args[0], "-test.run=^TestPairCLIChildHelper$")

	fullArgs := append([]string{"--addr", addr}, args...)
	cmd := exec.Command(py, execArgs...)
	cmd.Env = append(os.Environ(),
		"ANY_PAIR_CLI_TEST_ARGS="+strings.Join(fullArgs, "\x1f"),
		"ANY_DATA_DIR="+t.TempDir(),
	)
	inPipe, err := cmd.StdinPipe()
	require.NoError(t, err)
	c := &pairCLIChild{
		cmd:   cmd,
		stdin: inPipe,
		done:  make(chan int, 1),
	}
	cmd.Stdout = &c.stdout
	cmd.Stderr = &c.stderr
	require.NoError(t, cmd.Start())
	go func() {
		_ = cmd.Wait()
		c.done <- cmd.ProcessState.ExitCode()
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = inPipe.Close()
	})
	return c
}

func TestPairCLI_SignalsCancelSession(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGQUIT} {
		t.Run(sig.String(), func(t *testing.T) {
			f := newFakePairServer()
			c := startPairCLIChildWithDefaultSignals(t, startFakePairHTTP(t, f), false, "auth", "pair", "--no-qr")
			c.waitStderr(t, "Waiting for the other device")
			require.NoError(t, c.cmd.Process.Signal(sig))
			assert.Equal(t, 1, c.waitExit(t))
			assert.True(t, f.hasCall("DELETE /v1/auth/pair/p1"))
		})
	}
}

func TestPairCLI_IgnoredSIGHUPKeptRunning(t *testing.T) {
	f := newFakePairServer()
	c := startPairCLIChildWithDefaultSignals(t, startFakePairHTTP(t, f), true, "auth", "pair", "--no-qr")
	c.waitStderr(t, "Waiting for the other device")
	require.NoError(t, c.cmd.Process.Signal(syscall.SIGHUP))
	select {
	case code := <-c.done:
		require.Failf(t, "CLI exited on ignored SIGHUP", "code=%d stderr=%q", code, c.stderr.String())
	case <-time.After(400 * time.Millisecond):
	}
	require.NoError(t, c.cmd.Process.Signal(syscall.SIGINT))
	assert.Equal(t, 1, c.waitExit(t))
	assert.True(t, f.hasCall("DELETE /v1/auth/pair/p1"))
}

func TestPairCLI_DeadPipeHandling(t *testing.T) {
	t.Run("closed_stdout_reports_error_without_leaking_key", func(t *testing.T) {
		r, w, err := os.Pipe()
		require.NoError(t, err)
		require.NoError(t, r.Close())
		defer w.Close()

		f := newFakePairServer()
		f.mode = "managed"
		f.authFn = func(rw http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(rw).Encode(api.AuthResponse{AccountId: "Aacc"})
			f.snaps <- api.AuthPairSnapshot{State: "completed", AccountId: "Aacc"}
		}
		f.snaps <- api.AuthPairSnapshot{State: "granted", AccountId: "Aacc"}

		var stderr pairCLISyncBuf
		cmd := exec.Command(os.Args[0], "-test.run=^TestPairCLIChildHelper$")
		cmd.Env = append(os.Environ(),
			"ANY_PAIR_CLI_TEST_ARGS="+strings.Join([]string{"--addr", startFakePairHTTP(t, f), "auth", "pair", "--no-qr"}, "\x1f"),
			"ANY_DATA_DIR="+t.TempDir(),
		)
		cmd.Stdout = w
		cmd.Stderr = &stderr
		require.NoError(t, cmd.Start())
		_ = cmd.Wait()

		ws := cmd.ProcessState.Sys().(syscall.WaitStatus)
		assert.NotEqual(t, 0, cmd.ProcessState.ExitCode())
		assert.False(t, ws.Signaled(), "must not die from SIGPIPE")
		assert.Contains(t, strings.ToLower(stderr.String()), "stdout")
		assert.NotContains(t, stderr.String(), "SEEDSEEDSEED")
	})

	t.Run("closed_stderr_still_cancels_on_sigint", func(t *testing.T) {
		r, w, err := os.Pipe()
		require.NoError(t, err)
		f := newFakePairServer()
		f.snaps <- api.DevicePairSnapshot{State: "awaiting_approval", Peer: &api.PairPeerInfo{Name: "x"}}

		cmd := exec.Command(os.Args[0], "-test.run=^TestPairCLIChildHelper$")
		cmd.Env = append(os.Environ(),
			"ANY_PAIR_CLI_TEST_ARGS="+strings.Join([]string{"--addr", startFakePairHTTP(t, f), "devices", "pair", "--display", "--no-qr"}, "\x1f"),
			"ANY_DATA_DIR="+t.TempDir(),
		)
		cmd.Stdout = w
		cmd.Stderr = w
		inPipe, err := cmd.StdinPipe()
		require.NoError(t, err)
		defer inPipe.Close()
		require.NoError(t, cmd.Start())
		_ = w.Close()

		var seen bytes.Buffer
		buf := make([]byte, 4096)
		for !strings.Contains(seen.String(), "Approve this device?") {
			n, rerr := r.Read(buf)
			require.NoError(t, rerr)
			seen.Write(buf[:n])
		}
		require.NoError(t, r.Close())
		require.NoError(t, cmd.Process.Signal(syscall.SIGINT))
		_ = cmd.Wait()
		assert.True(t, f.hasCall("DELETE /v1/devices/pair/p1"))
	})
}

func TestPairCLI_NonPairingStdinExitsOnSignal(t *testing.T) {
	c := startPairCLIChild(t, "127.0.0.1:1", "auth", "login", "--mnemonic-stdin")
	time.Sleep(150 * time.Millisecond)
	require.NoError(t, c.cmd.Process.Signal(syscall.SIGINT))
	assert.NotEqual(t, 0, c.waitExit(t))
}
