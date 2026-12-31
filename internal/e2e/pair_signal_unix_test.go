//go:build !windows

package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/client"
)

var pairHangupSignal os.Signal = syscall.SIGHUP

func stopPairServerProcess(cmd *exec.Cmd) {
	_ = cmd.Process.Signal(syscall.SIGTERM)
}

func (e *pairEnv) runCLIDefaultHangup(t *testing.T, p *peer, controlTok string, args ...string) *pairCLIProc {
	t.Helper()
	if !signal.Ignored(syscall.SIGHUP) && !signal.Ignored(syscall.SIGQUIT) {
		return e.runCLI(t, p, controlTok, args...)
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("SIGHUP/SIGQUIT is ignored by parent runner and python3 is unavailable to reset it")
	}
	c := &pairCLIProc{done: make(chan int, 1)}
	script := "import os, signal, sys; signal.signal(signal.SIGHUP, signal.SIG_DFL); signal.signal(signal.SIGQUIT, signal.SIG_DFL); os.execvp(sys.argv[1], sys.argv[1:])"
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

func runPairUnixE2ESubtests(t *testing.T, env *pairEnv, devA *peer, clA *client.Client, wantAccountID string) {
	t.Run("sigterm_and_sigquit_cancel_holder_cleanly", func(t *testing.T) {
		for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGQUIT} {
			t.Run(sig.String(), func(t *testing.T) {
				hCLI := env.runCLIDefaultHangup(t, devA, "", "devices", "pair", "--display", "--no-qr")
				_ = hCLI.waitStderrMatch(t, `Pairing token: (\S+)`)
				require.NoError(t, hCLI.cmd.Process.Signal(sig))
				assert.Equal(t, 1, hCLI.waitExit(t), hCLI.stderr.String())

				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				next, err := clA.DevicePairStart(ctx, api.DevicePairStartRequest{Mode: "display"})
				require.NoError(t, err)
				require.NoError(t, clA.DevicePairCancel(ctx, next.PairingId))
			})
		}
	})

	t.Run("sigint_after_managed_claim_finishes_authorize_within_grace", func(t *testing.T) {
		devM, tokM := env.startManaged(t, "devM-sig-claim")
		target, err := url.Parse(devM.base)
		require.NoError(t, err)
		rp := httputil.NewSingleHostReverseProxy(target)
		rp.FlushInterval = -1

		inAuth := make(chan struct{})
		releaseAuth := make(chan struct{})
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/v1/auth" {
				close(inAuth)
				<-releaseAuth
			}
			rp.ServeHTTP(w, r)
		}))
		t.Cleanup(proxy.Close)

		proxyPeer := &peer{name: "devM-sig-proxy", addr: proxy.Listener.Addr().String(), dataDir: devM.dataDir, base: proxy.URL}
		jCLI := env.runCLI(t, proxyPeer, tokM, "auth", "pair", "--no-qr", "--yes")
		tok := jCLI.waitStderrMatch(t, `Pairing token: (\S+)`)

		hCLI := env.runCLI(t, devA, "", "devices", "pair", "--yes", "--no-qr")
		_, _ = io.WriteString(hCLI.stdin, tok+"\n")
		code := hCLI.waitStderrMatch(t, `Verification code: (\d{6})`)
		_, _ = io.WriteString(jCLI.stdin, code+"\n")

		select {
		case <-inAuth:
		case <-time.After(30 * time.Second):
			require.FailNow(t, "managed POST /v1/auth never arrived")
		}
		require.NoError(t, jCLI.cmd.Process.Signal(syscall.SIGINT))
		time.Sleep(50 * time.Millisecond)
		close(releaseAuth)

		assert.Equal(t, 1, jCLI.waitExit(t), jCLI.stderr.String())
		assert.Contains(t, jCLI.stderr.String(), "authorized on server before signal")
		assert.Equal(t, 0, hCLI.waitExit(t), hCLI.stderr.String())

		var jOut struct {
			AccountId  string `json:"accountId"`
			AccountKey string `json:"accountKey"`
		}
		require.NoError(t, json.Unmarshal([]byte(jCLI.stdout.String()), &jOut), "stdout=%q", jCLI.stdout.String())
		assert.Equal(t, wantAccountID, jOut.AccountId)
		assert.NotEmpty(t, jOut.AccountKey)
		assert.NotContains(t, jCLI.stderr.String(), jOut.AccountKey)

		clM := client.New(devM.addr, 30*time.Second).WithControlToken(tokM)
		st, err := clM.AuthStatus(t.Context())
		require.NoError(t, err)
		assert.True(t, st.Authorized || st.Login != nil)
	})

	t.Run("managed_cli_dead_stdout_reports_undelivered_key", func(t *testing.T) {
		sh, err := exec.LookPath("sh")
		if err != nil {
			t.Skip("sh unavailable")
		}
		t.Run("broken_pipe", func(t *testing.T) {
			devM, tokM := env.startManaged(t, "devM-dead-out-broken_pipe")
			jCLI := &pairCLIProc{done: make(chan int, 1)}
			r, w, err := os.Pipe()
			require.NoError(t, err)
			require.NoError(t, r.Close())
			t.Cleanup(func() { _ = w.Close() })
			jCLI.cmd = exec.Command(env.bin, "--addr", devM.addr, "auth", "pair", "--no-qr", "--yes")
			jCLI.cmd.Stdout = w
			jCLI.cmd.Env = append(os.Environ(), "ANY_DATA_DIR="+devM.dataDir, "ANY_CONTROL_TOKEN="+tokM)
			jCLI.cmd.Stderr = &jCLI.stderr
			jCLI.stdin, err = jCLI.cmd.StdinPipe()
			require.NoError(t, err)
			require.NoError(t, jCLI.cmd.Start())
			go func() {
				_ = jCLI.cmd.Wait()
				jCLI.done <- jCLI.cmd.ProcessState.ExitCode()
			}()
			t.Cleanup(func() { _ = jCLI.cmd.Process.Kill() })

			tok := jCLI.waitStderrMatch(t, `Pairing token: (\S+)`)
			hCLI := env.runCLI(t, devA, "", "devices", "pair", "--yes", "--no-qr")
			_, _ = io.WriteString(hCLI.stdin, tok+"\n")
			code := hCLI.waitStderrMatch(t, `Verification code: (\d{6})`)
			_, _ = io.WriteString(jCLI.stdin, code+"\n")

			assert.NotEqual(t, 0, jCLI.waitExit(t), jCLI.stderr.String())
			assert.Equal(t, 0, hCLI.waitExit(t), hCLI.stderr.String())
			assert.Contains(t, jCLI.stderr.String(), "ERROR: account key was claimed")
			assert.NotContains(t, jCLI.stderr.String(), "written to stdout")

			clM := client.New(devM.addr, 30*time.Second).WithControlToken(tokM)
			st, err := clM.AuthStatus(t.Context())
			require.NoError(t, err)
			assert.True(t, st.Authorized || st.Login != nil)
		})

		for _, tc := range []struct {
			name   string
			script string
		}{
			{name: "closed_fd", script: `exec "$1" --addr "$2" auth pair --no-qr --yes >&-`},
			{name: "dev_null", script: `exec "$1" --addr "$2" auth pair --no-qr --yes >/dev/null`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				devM, tokM := env.startManaged(t, "devM-dead-out-"+tc.name)
				jCLI := &pairCLIProc{done: make(chan int, 1)}
				jCLI.cmd = exec.Command(sh, "-c", tc.script, "sh", env.bin, devM.addr)
				jCLI.cmd.Env = append(os.Environ(), "ANY_DATA_DIR="+devM.dataDir, "ANY_CONTROL_TOKEN="+tokM)
				jCLI.cmd.Stderr = &jCLI.stderr
				require.NoError(t, jCLI.cmd.Start())
				go func() {
					_ = jCLI.cmd.Wait()
					jCLI.done <- jCLI.cmd.ProcessState.ExitCode()
				}()
				t.Cleanup(func() { _ = jCLI.cmd.Process.Kill() })

				assert.Equal(t, 1, jCLI.waitExit(t), jCLI.stderr.String())
				assert.Contains(t, jCLI.stderr.String(), os.DevNull)
				assert.NotContains(t, jCLI.stderr.String(), "Pairing token:")

				clM := client.New(devM.addr, 30*time.Second).WithControlToken(tokM)
				st, err := clM.AuthStatus(t.Context())
				require.NoError(t, err)
				assert.False(t, st.Authorized)
				assert.Nil(t, st.Login)
			})
		}
	})
}
