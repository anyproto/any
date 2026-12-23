package server

import (
	"bytes"
	"context"
	"net"
	"runtime/pprof"
	"strings"
	"syscall"
	"testing"
	"time"

	anysyncsdk "github.com/anyproto/any-sync-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/config"
)

func withListenerFD(t *testing.T, ln net.Listener, fn func(fd int) error) {
	t.Helper()
	tcpLn, ok := ln.(*net.TCPListener)
	require.True(t, ok, "expected *net.TCPListener, got %T", ln)
	rc, err := tcpLn.SyscallConn()
	require.NoError(t, err)
	var ferr error
	require.NoError(t, rc.Control(func(fd uintptr) { ferr = fn(int(fd)) }))
	require.NoError(t, ferr)
}

// defunctListener puts an unbound socket on the listening fd with dup3,
// matching what mobile suspension leaves behind: new dials get ECONNREFUSED
// while a goroutine parked in Accept receives no epoll wakeup.
func defunctListener(t *testing.T, rl *relistener) {
	t.Helper()
	rl.mu.Lock()
	inner := rl.inner
	rl.mu.Unlock()
	require.NotNil(t, inner)
	withListenerFD(t, inner, func(fd int) error {
		s, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_NONBLOCK|syscall.SOCK_CLOEXEC, 0)
		if err != nil {
			return err
		}
		defer syscall.Close(s)
		return syscall.Dup3(s, fd, syscall.O_CLOEXEC)
	})
}

// shutdownListener calls shutdown(2) on the listening fd so Accept fails.
func shutdownListener(t *testing.T, ln net.Listener) {
	t.Helper()
	withListenerFD(t, ln, func(fd int) error {
		return syscall.Shutdown(fd, syscall.SHUT_RDWR)
	})
}

func relistenerAcceptGoroutine(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, pprof.Lookup("goroutine").WriteTo(&buf, 2))
	for g := range strings.SplitSeq(buf.String(), "\n\n") {
		if strings.Contains(g, "(*relistener).Accept") {
			header, _, _ := strings.Cut(g, "\n")
			return header
		}
	}
	return ""
}

func TestRelistener_DefunctSocketRevivesAndKeepsStream(t *testing.T) {
	srv := startControlledServer(t, RunOptions{}, "", "")
	ctl, addr, runErr := srv.ctl, srv.addr, srv.runErr
	var rec deviceStateRecorder
	ctl.d.onDeviceState = rec.record
	bootTestAccountHTTP(t, addr, "", `{}`)
	stream := openTestEventStream(t, addr)
	testPublishDeviceEvent(t, addr, "before.defunct")
	stream.want(t, "before.defunct")

	defunctListener(t, ctl.ln)
	time.Sleep(50 * time.Millisecond)
	require.ErrorIs(t, testCheckHealth(addr), syscall.ECONNREFUSED)
	assert.Contains(t, relistenerAcceptGoroutine(t), "IO wait")
	select {
	case err := <-runErr:
		t.Fatalf("RunWith exited on defunct socket: %v", err)
	default:
	}

	// Background call also checks and replaces a dead listener (e.g. silent push).
	gotAddr, gen, err := ctl.SetDeviceState(anysyncsdk.DeviceBackground, 0)
	require.NoError(t, err)
	assert.Equal(t, addr, gotAddr)
	assert.Equal(t, int64(2), gen)
	require.NoError(t, testCheckHealth(gotAddr))
	testPublishDeviceEvent(t, gotAddr, "after.bg")
	stream.want(t, "after.bg")

	// Foreground call after another defunct listener revives again and bumps gen.
	defunctListener(t, ctl.ln)
	require.ErrorIs(t, testCheckHealth(addr), syscall.ECONNREFUSED)
	gotAddr, gen, err = ctl.SetDeviceState(anysyncsdk.DeviceForeground, 0)
	require.NoError(t, err)
	assert.Equal(t, addr, gotAddr)
	assert.Equal(t, int64(3), gen)
	require.NoError(t, testCheckHealth(gotAddr))
	testPublishDeviceEvent(t, gotAddr, "after.fg")
	stream.want(t, "after.fg")

	calls := rec.snapshot()
	require.Len(t, calls, 2)
	assert.Equal(t, anysyncsdk.DeviceBackground, calls[0].state)
	assert.True(t, calls[0].socketsLost)
	assert.Equal(t, anysyncsdk.DeviceForeground, calls[1].state)
	assert.True(t, calls[1].socketsLost)
}

func TestRelistener_ShutdownSocketSurvivesAndRevives(t *testing.T) {
	srv := startControlledServer(t, RunOptions{}, "", "")
	ctl, addr, runErr := srv.ctl, srv.addr, srv.runErr
	ctl.ln.mu.Lock()
	inner := ctl.ln.inner
	ctl.ln.mu.Unlock()
	require.NotNil(t, inner)

	shutdownListener(t, inner)
	time.Sleep(50 * time.Millisecond)
	require.Error(t, testCheckHealth(addr))
	select {
	case err := <-runErr:
		t.Fatalf("RunWith exited on failed Accept: %v", err)
	default:
	}

	gotAddr, gen, err := ctl.SetDeviceState(anysyncsdk.DeviceForeground, 0)
	require.NoError(t, err)
	assert.Equal(t, addr, gotAddr)
	assert.Equal(t, int64(2), gen)
	require.NoError(t, testCheckHealth(gotAddr))
}

func TestPlainListener_ShutdownExitsRunWith(t *testing.T) {
	cfg := config.Defaults()
	cfg.DataDir = t.TempDir()
	cfg.Listen.Addr = "127.0.0.1:0"
	cfg.Network.Nodeconf = string(config.NodeconfPlaceholder())
	cfg.Index.Embedder = "none"
	cfg.WebUI.Enabled = false

	rawLnCh := make(chan net.Listener, 1)
	ready := make(chan string, 1)
	runErr := make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	go func() {
		runErr <- RunWith(ctx, cfg, RunOptions{
			Ready: func(a string) { ready <- a },
			Listen: func(network, address string) (net.Listener, error) {
				ln, err := net.Listen(network, address)
				if err == nil {
					rawLnCh <- ln
				}
				return ln, err
			},
		})
	}()

	<-ready
	rawLn := <-rawLnCh
	time.Sleep(50 * time.Millisecond)
	shutdownListener(t, rawLn)

	select {
	case err := <-runErr:
		require.Error(t, err)
		assert.Contains(t, err.Error(), "listen:")
	case <-time.After(5 * time.Second):
		t.Fatal("CLI server without Control did not exit on listener failure")
	}
}
