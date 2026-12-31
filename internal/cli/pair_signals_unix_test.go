//go:build !windows

package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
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
		assert.Contains(t, stderr.String(), "ERROR: account key was claimed")
		assert.Contains(t, strings.ToLower(stderr.String()), "stdout")
		assert.NotContains(t, stderr.String(), "SEEDSEEDSEED")
	})

	t.Run("managed_null_and_closed_stdout_refused_before_claim", func(t *testing.T) {
		sh, err := exec.LookPath("sh")
		if err != nil {
			t.Skip("sh unavailable")
		}
		for _, tc := range []struct {
			name   string
			script string
		}{
			{name: "closed_fd", script: `exec "$1" -test.run=^TestPairCLIChildHelper$ >&-`},
			{name: "dev_null", script: `exec "$1" -test.run=^TestPairCLIChildHelper$ >/dev/null`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFakePairServer()
				f.mode = "managed"
				f.snaps <- api.AuthPairSnapshot{State: "granted", AccountId: "Aacc"}

				var stderr pairCLISyncBuf
				cmd := exec.Command(sh, "-c", tc.script, "sh", os.Args[0])
				cmd.Env = append(os.Environ(),
					"ANY_PAIR_CLI_TEST_ARGS="+strings.Join([]string{"--addr", startFakePairHTTP(t, f), "auth", "pair", "--no-qr"}, "\x1f"),
					"ANY_DATA_DIR="+t.TempDir(),
				)
				cmd.Stderr = &stderr
				require.NoError(t, cmd.Start())
				_ = cmd.Wait()

				assert.Equal(t, 1, cmd.ProcessState.ExitCode(), "stderr=%s", stderr.String())
				assert.Contains(t, stderr.String(), os.DevNull)
				assert.False(t, f.hasCall("POST /v1/auth/pair"), "must refuse before starting pairing session")
				assert.False(t, f.hasCall("POST /v1/auth/pair/p1/claim"), "must refuse before claiming key")
				assert.NotContains(t, stderr.String(), "SEEDSEEDSEED")
			})
		}
	})

	t.Run("write_auth_output_null_guard_defense_in_depth", func(t *testing.T) {
		null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		require.NoError(t, err)
		defer null.Close()

		var errBuf bytes.Buffer
		r := &authPairRunner{
			stdout:     null,
			outErr:     &pairStderr{w: &errBuf},
			claimedKey: "SEEDSEEDSEED",
		}
		err = r.writeAuthOutput(api.AuthPairSnapshot{State: "completed", AccountId: "Aacc"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), os.DevNull)
		assert.Contains(t, errBuf.String(), "ERROR: account key was claimed")
		assert.NotContains(t, errBuf.String(), "SEEDSEEDSEED")
	})

	t.Run("null_device_opened_read_write_allowed_for_non_claim", func(t *testing.T) {
		for name, tc := range map[string]struct {
			args []string
			snap any
		}{
			"standalone_joiner": {[]string{"auth", "pair", "--no-qr"}, api.AuthPairSnapshot{State: "completed", AccountId: "Aacc", PeerId: "12D3KooW"}},
			"holder":            {[]string{"devices", "pair", "--display", "--no-qr"}, api.DevicePairSnapshot{State: "completed", PeerId: "12D3KooW", KeySent: true}},
		} {
			t.Run(name, func(t *testing.T) {
				f := newFakePairServer()
				f.snaps <- tc.snap
				f.snaps <- api.SubscribeClosedSessionEnded
				null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
				require.NoError(t, err)
				defer null.Close()

				var stderr pairCLISyncBuf
				cmd := exec.Command(os.Args[0], "-test.run=^TestPairCLIChildHelper$")
				cmd.Env = append(os.Environ(),
					"ANY_DATA_DIR="+t.TempDir(),
					"ANY_PAIR_CLI_TEST_ARGS="+strings.Join(append([]string{"--addr", startFakePairHTTP(t, f)}, tc.args...), "\x1f"),
				)
				cmd.Stdout, cmd.Stderr = null, &stderr
				_ = cmd.Run()
				assert.Equal(t, 0, cmd.ProcessState.ExitCode(), stderr.String())
			})
		}
	})

	t.Run("devices_pair_closed_stdout_ignores_sigpipe", func(t *testing.T) {
		r, w, err := os.Pipe()
		require.NoError(t, err)
		require.NoError(t, r.Close())
		defer w.Close()

		f := newFakePairServer()
		f.snaps <- api.DevicePairSnapshot{State: "completed", PeerId: "12D3KooW", KeySent: true}
		f.snaps <- api.SubscribeClosedSessionEnded

		var stderr pairCLISyncBuf
		cmd := exec.Command(os.Args[0], "-test.run=^TestPairCLIChildHelper$")
		cmd.Env = append(os.Environ(),
			"ANY_PAIR_CLI_TEST_ARGS="+strings.Join([]string{"--addr", startFakePairHTTP(t, f), "devices", "pair", "--display", "--no-qr"}, "\x1f"),
			"ANY_DATA_DIR="+t.TempDir(),
		)
		cmd.Stdout = w
		cmd.Stderr = &stderr
		require.NoError(t, cmd.Start())
		_ = cmd.Wait()

		ws := cmd.ProcessState.Sys().(syscall.WaitStatus)
		assert.NotEqual(t, 0, cmd.ProcessState.ExitCode())
		assert.False(t, ws.Signaled(), "devices pair must ignore SIGPIPE on closed stdout")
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

func TestPairCLI_SignalCancelsSession(t *testing.T) {
	const joinDel, holdDel = "DELETE /v1/auth/pair/p1", "DELETE /v1/devices/pair/p1"
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run("joiner_waiting_"+sig.String(), func(t *testing.T) {
			f := newFakePairServer()
			c := startPairCLIChild(t, startFakePairHTTP(t, f), "auth", "pair", "--no-qr")
			c.waitStderr(t, "Waiting for the other device")
			require.NoError(t, c.cmd.Process.Signal(sig))
			assert.Equal(t, 1, c.waitExit(t))
			assert.True(t, f.hasCall(joinDel))
		})
		t.Run("holder_at_prompt_"+sig.String(), func(t *testing.T) {
			f := newFakePairServer()
			f.snaps <- api.DevicePairSnapshot{State: "awaiting_approval", Peer: &api.PairPeerInfo{Name: "x"}}
			c := startPairCLIChild(t, startFakePairHTTP(t, f), "devices", "pair")
			_, _ = io.WriteString(c.stdin, "TOK\n")
			c.waitStderr(t, "Approve this device?")
			require.NoError(t, c.cmd.Process.Signal(sig))
			assert.Equal(t, 1, c.waitExit(t))
			assert.True(t, f.hasCall(holdDel))
		})
		t.Run("holder_code_shown_"+sig.String(), func(t *testing.T) {
			f := newFakePairServer()
			f.snaps <- api.DevicePairSnapshot{State: "awaiting_approval", Peer: &api.PairPeerInfo{Name: "x"}}
			c := startPairCLIChild(t, startFakePairHTTP(t, f), "devices", "pair", "--yes")
			_, _ = io.WriteString(c.stdin, "TOK\n")
			c.waitStderr(t, "Verification code:")
			require.NoError(t, c.cmd.Process.Signal(sig))
			assert.Equal(t, 1, c.waitExit(t))
			assert.True(t, f.hasCall(holdDel))
		})
	}
}

func TestPairCLI_ManagedSignalGrace(t *testing.T) {
	const joinDel = "DELETE /v1/auth/pair/p1"

	t.Run("signal_during_in_flight_claim_finishes_authorize_without_delete", func(t *testing.T) {
		inClaim := make(chan struct{})
		release := make(chan struct{})
		f := newFakePairServer()
		f.mode = "managed"
		f.claimFn = func(w http.ResponseWriter, _ *http.Request) {
			close(inClaim)
			<-release
			_ = json.NewEncoder(w).Encode(api.AuthPairClaimResponse{AccountId: "Aacc", AccountKey: "SEEDSEEDSEED"})
		}
		f.authFn = func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(api.AuthResponse{AccountId: "Aacc"})
		}
		f.snaps <- api.AuthPairSnapshot{State: "granted", AccountId: "Aacc"}
		c := startPairCLIChild(t, startFakePairHTTP(t, f), "auth", "pair", "--no-qr", "--yes")
		select {
		case <-inClaim:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "POST /claim was never reached")
		}
		require.NoError(t, c.cmd.Process.Signal(syscall.SIGINT))
		time.Sleep(40 * time.Millisecond)
		close(release)
		assert.Equal(t, 1, c.waitExit(t), "stderr=%s", c.stderr.String())
		assert.Contains(t, c.stdout.String(), "SEEDSEEDSEED")
		assert.NotContains(t, c.stderr.String(), "SEEDSEEDSEED")
		assert.Contains(t, c.stderr.String(), "authorized on server before signal")
		assert.True(t, f.hasCall("POST /v1/auth"))
		assert.False(t, f.hasCall(joinDel), "must not send DELETE once key was claimed and authorized")
	})

	t.Run("signal_during_authorize_finishes_within_grace_without_delete", func(t *testing.T) {
		inAuth := make(chan struct{})
		release := make(chan struct{})
		f := newFakePairServer()
		f.mode = "managed"
		f.authFn = func(w http.ResponseWriter, _ *http.Request) {
			close(inAuth)
			<-release
			_ = json.NewEncoder(w).Encode(api.AuthResponse{AccountId: "Aacc"})
		}
		f.snaps <- api.AuthPairSnapshot{State: "granted", AccountId: "Aacc"}
		c := startPairCLIChild(t, startFakePairHTTP(t, f), "auth", "pair", "--no-qr", "--yes")
		select {
		case <-inAuth:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "POST /v1/auth was never reached")
		}
		require.NoError(t, c.cmd.Process.Signal(syscall.SIGINT))
		time.Sleep(40 * time.Millisecond)
		close(release)
		assert.Equal(t, 1, c.waitExit(t), "stderr=%s", c.stderr.String())
		assert.Contains(t, c.stdout.String(), "SEEDSEEDSEED")
		assert.Contains(t, c.stderr.String(), "authorized on server before signal")
		assert.False(t, f.hasCall(joinDel))
	})
}

func TestPairCLI_HolderKeySentSignalWarnings(t *testing.T) {
	t.Run("sigint_after_key_sent_warns", func(t *testing.T) {
		f := newFakePairServer()
		f.snaps <- api.DevicePairSnapshot{State: "granted", KeySent: true}
		c := startPairCLIChild(t, startFakePairHTTP(t, f), "devices", "pair", "--display", "--no-qr")
		c.waitStderr(t, "Account key sent")
		require.NoError(t, c.cmd.Process.Signal(syscall.SIGINT))
		assert.Equal(t, 1, c.waitExit(t), "stderr=%s", c.stderr.String())
		assert.Contains(t, c.stderr.String(), "WARNING: account key was already sent")
	})

	t.Run("does_not_warn_when_key_not_sent", func(t *testing.T) {
		f := newFakePairServer()
		f.holderGetSnap = &api.DevicePairSnapshot{PairingId: "p1", State: "failed", KeySent: false}
		c := startPairCLIChild(t, startFakePairHTTP(t, f), "devices", "pair", "--display", "--no-qr")
		c.waitStderr(t, "Waiting for the joining device")
		require.NoError(t, c.cmd.Process.Signal(syscall.SIGINT))
		assert.Equal(t, 1, c.waitExit(t))
		assert.NotContains(t, c.stderr.String(), "WARNING: account key was already sent")
	})

	t.Run("warns_via_post_cancel_get_when_grant_raced_sigint", func(t *testing.T) {
		f := newFakePairServer()
		f.holderGetSnap = &api.DevicePairSnapshot{PairingId: "p1", State: "failed", KeySent: true}
		c := startPairCLIChild(t, startFakePairHTTP(t, f), "devices", "pair", "--display", "--no-qr")
		c.waitStderr(t, "Waiting for the joining device")
		require.NoError(t, c.cmd.Process.Signal(syscall.SIGINT))
		assert.Equal(t, 1, c.waitExit(t))
		assert.Contains(t, c.stderr.String(), "WARNING: account key was already sent")
	})
}

func TestPairCLI_StartPostSignalGraceCancelsSession(t *testing.T) {
	inStart := make(chan struct{})
	release := make(chan struct{})
	f := newFakePairServer()
	f.startFn = func(w http.ResponseWriter, _ *http.Request) {
		close(inStart)
		<-release
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(api.PairStartResponse{
			PairingId: "p1",
			Mode:      "display",
			Payload:   "ANYPAIR1" + strings.Repeat("A", 64),
			ExpiresAt: time.Now().UTC().Add(2 * time.Minute),
		})
	}
	c := startPairCLIChild(t, startFakePairHTTP(t, f), "auth", "pair", "--no-qr")
	select {
	case <-inStart:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "POST /v1/auth/pair was never reached")
	}
	require.NoError(t, c.cmd.Process.Signal(syscall.SIGINT))
	time.Sleep(30 * time.Millisecond)
	close(release)
	assert.Equal(t, 1, c.waitExit(t), "stderr=%s", c.stderr.String())
	assert.True(t, f.hasCall("DELETE /v1/auth/pair/p1"), "expected session cancel after in-flight start completed")
}

func TestPairCLI_FailedCancelWarnsOnStderr(t *testing.T) {
	f := newFakePairServer()
	f.deleteErr = http.StatusInternalServerError
	c := startPairCLIChild(t, startFakePairHTTP(t, f), "auth", "pair", "--no-qr")
	c.waitStderr(t, "Waiting for the other device")
	require.NoError(t, c.cmd.Process.Signal(syscall.SIGINT))
	assert.Equal(t, 1, c.waitExit(t))
	assert.Contains(t, c.stderr.String(), "WARNING: failed to cancel pairing session")
}

type fakeStatFileInfo struct {
	os.FileInfo
	mode os.FileMode
	sys  any
}

func (f fakeStatFileInfo) Mode() os.FileMode { return f.mode }
func (f fakeStatFileInfo) Sys() any          { return f.sys }

func TestPairCLI_NullDeviceDetection(t *testing.T) {
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	require.NoError(t, err)
	defer devNull.Close()
	assert.True(t, isNullDeviceFile(devNull))

	devZero, err := os.Open("/dev/zero")
	require.NoError(t, err)
	defer devZero.Close()
	assert.False(t, isNullDeviceFile(devZero), "non-null character device must not be treated as /dev/null")

	tmpFile, err := os.CreateTemp(t.TempDir(), "out")
	require.NoError(t, err)
	defer tmpFile.Close()
	assert.False(t, isNullDeviceFile(tmpFile))

	ni, err := os.Stat(os.DevNull)
	require.NoError(t, err)
	ns, ok := ni.Sys().(*syscall.Stat_t)
	require.True(t, ok)

	// Separate inode with the same character-device rdev (e.g. private /dev/null mount).
	sameRdev := *ns
	sameRdev.Ino++
	altNull := fakeStatFileInfo{FileInfo: ni, mode: ni.Mode(), sys: &sameRdev}
	assert.False(t, os.SameFile(altNull, ni))
	assert.True(t, isNullDeviceInfo(altNull, ni, nil), "char device matching /dev/null rdev must be detected")

	// Separate inode with a different rdev must NOT match (guards against accepting all char devices).
	otherRdev := *ns
	otherRdev.Ino++
	otherRdev.Rdev++
	altChar := fakeStatFileInfo{FileInfo: ni, mode: ni.Mode(), sys: &otherRdev}
	assert.False(t, isNullDeviceInfo(altChar, ni, nil), "char device with different rdev must not match")

	// Regular file mode must never match even if sys carries the same rdev.
	regInfo := fakeStatFileInfo{FileInfo: ni, mode: 0o600, sys: &sameRdev}
	assert.False(t, isNullDeviceInfo(regInfo, ni, nil))

	// Missing or regular-file /dev/null falls back to platform rdev on Linux/Darwin.
	wantFallback := runtime.GOOS == "linux" || runtime.GOOS == "darwin"
	zeroStat := syscall.Stat_t{Ino: ns.Ino + 10}
	regDevNull := fakeStatFileInfo{FileInfo: ni, mode: 0o600, sys: &zeroStat}
	zeroInfo, err := devZero.Stat()
	require.NoError(t, err)
	assert.Equal(t, wantFallback, isNullDeviceInfo(altNull, nil, os.ErrNotExist))
	assert.Equal(t, wantFallback, isNullDeviceInfo(altNull, regDevNull, nil))
	assert.False(t, isNullDeviceInfo(zeroInfo, nil, os.ErrNotExist))
	assert.False(t, isNullDeviceInfo(zeroInfo, regDevNull, nil))
}
