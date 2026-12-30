//go:build !windows

package e2e

import (
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

var pairHangupSignal os.Signal = syscall.SIGHUP

func (e *pairEnv) runCLIDefaultHangup(t *testing.T, p *peer, controlTok string, args ...string) *pairCLIProc {
	t.Helper()
	if !signal.Ignored(syscall.SIGHUP) {
		return e.runCLI(t, p, controlTok, args...)
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("SIGHUP is ignored by parent runner and python3 is unavailable to reset it")
	}
	c := &pairCLIProc{done: make(chan int, 1)}
	script := "import os, signal, sys; signal.signal(signal.SIGHUP, signal.SIG_DFL); os.execvp(sys.argv[1], sys.argv[1:])"
	cmdArgs := append([]string{"-c", script, e.bin, "--addr", p.addr}, args...)
	c.cmd = exec.Command(py, cmdArgs...)
	c.cmd.Env = append(os.Environ(), "ANY_DATA_DIR="+p.dataDir, "ANY_CONTROL_TOKEN="+controlTok)
	c.cmd.Stdout, c.cmd.Stderr = &c.stdout, &c.stderr
	c.stdin, err = c.cmd.StdinPipe()
	require.NoError(t, err)
	require.NoError(t, c.cmd.Start())
	go func() {
		_ = c.cmd.Wait()
		c.done <- c.cmd.ProcessState.ExitCode()
	}()
	t.Cleanup(func() { _ = c.cmd.Process.Kill() })
	return c
}

func makePairAddrFIFO(t *testing.T, path string) (openReader func(), ok bool) {
	t.Helper()
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	return func() {
		r, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		require.NoError(t, err)
		t.Cleanup(func() { _ = r.Close() })
	}, true
}
