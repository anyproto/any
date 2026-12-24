package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	anysyncsdk "github.com/anyproto/any-sync-sdk"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/config"
)

// runServer runs a whole server that requires tokens, offline, and returns
// its address. stop ends it and waits; the test's end does so too.
func runServer(t *testing.T, root, addr, mode string, opts ...func(*RunOptions)) (bound string, stop func()) {
	t.Helper()
	cfg := config.Defaults()
	cfg.DataDir, cfg.Listen.Addr, cfg.Mode = root, addr, mode
	cfg.Network, _ = placeholderNetwork(t)
	cfg.Index.Enabled, cfg.P2P.Enabled = false, new(bool)
	cfg.Auth.RequireTokens = true
	ctx, cancel := context.WithCancel(context.Background())
	ready, done := make(chan string, 1), make(chan error, 1)
	run := RunOptions{Ready: func(addr string) { ready <- addr }}
	for _, opt := range opts {
		opt(&run)
	}
	go func() {
		done <- RunWith(ctx, cfg, run)
		close(done)
	}()
	stop = func() {
		cancel()
		assert.NoError(t, <-done)
	}
	select {
	case bound = <-ready:
		t.Cleanup(stop)
	case err := <-done:
		require.NoError(t, err, "the server did not start")
	}
	return bound, stop
}

func callServer(t *testing.T, method, addr, path, token string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, "http://"+addr+path, strings.NewReader("{}"))
	require.NoError(t, err)
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	req.Header.Set(echo.HeaderAuthorization, "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(raw)
}

// TestServerToken_TwoServers runs two standalone servers on one data root:
// each leaves its own token, which signs in, and takes only its own file away.
func TestServerToken_TwoServers(t *testing.T) {
	root := t.TempDir()
	one, stopOne := runServer(t, root, "127.0.0.1:0", config.ModeStandalone)
	two, _ := runServer(t, root, "127.0.0.1:0", config.ModeStandalone)
	tokenOne, fileOne := ReadServerToken(root, one)
	tokenTwo, fileTwo := ReadServerToken(root, two)
	if runtime.GOOS != "windows" {
		info, err := os.Stat(fileOne)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "only the user reads it")
	}
	for addr, own := range map[string]string{one: tokenOne, two: tokenTwo} {
		status, body := callServer(t, http.MethodPost, addr, "/v1/auth", own)
		assert.Equal(t, http.StatusOK, status, body)
		status, body = callServer(t, http.MethodGet, addr, "/v1/account", own)
		assert.Equal(t, http.StatusOK, status, body)
	}
	status, _ := callServer(t, http.MethodGet, two, "/v1/auth", tokenOne)
	assert.Equal(t, http.StatusUnauthorized, status, "the other server's token")

	stopOne()
	assert.NoFileExists(t, fileOne)
	assert.FileExists(t, fileTwo)
}

// TestServerToken_Restart: a server replaces the file that a killed one left
// at its address.
func TestServerToken_Restart(t *testing.T) {
	root := t.TempDir()
	addr, stop := runServer(t, root, "127.0.0.1:0", config.ModeStandalone)
	old, file := ReadServerToken(root, addr)
	stop()
	require.NoError(t, os.WriteFile(file, []byte(old+"\n"), 0o600))

	runServer(t, root, addr, config.ModeStandalone)
	token, _ := ReadServerToken(root, addr)
	assert.NotEqual(t, old, token)
	status, _ := callServer(t, http.MethodGet, addr, "/v1/auth", token)
	assert.Equal(t, http.StatusOK, status)
	status, _ = callServer(t, http.MethodGet, addr, "/v1/auth", old)
	assert.Equal(t, http.StatusUnauthorized, status, "the token before")
}

// TestServerToken_ReplacedListener: a server that moves to another port keeps
// its token, in the file of its new address, and takes that file away.
func TestServerToken_ReplacedListener(t *testing.T) {
	root := t.TempDir()
	var first *killableListener
	var ctl *Control
	addr, stop := runServer(t, root, "127.0.0.1:0", config.ModeStandalone, func(o *RunOptions) {
		o.Control = func(c *Control) { ctl = c }
		o.Listen = func(network, addr string) (net.Listener, error) {
			if first != nil && addr == first.Addr().String() {
				return nil, syscall.EADDRINUSE // another program has the port
			}
			ln, err := net.Listen(network, addr)
			if err != nil || first != nil {
				return ln, err
			}
			first = newKillableListener(ln)
			return first, nil
		}
	})
	token, old := ReadServerToken(root, addr)
	require.NotEmpty(t, token)

	first.killParked()
	next, _, err := ctl.SetDeviceState(anysyncsdk.DeviceForeground, 0)
	require.NoError(t, err)
	moved, file := ReadServerToken(root, next)
	assert.Equal(t, token, moved)
	assert.NoFileExists(t, old)
	status, body := callServer(t, http.MethodGet, next, "/v1/auth", token)
	assert.Equal(t, http.StatusOK, status, body)

	stop()
	assert.NoFileExists(t, file)
}

// TestServerToken_Managed: a managed server leaves no token.
func TestServerToken_Managed(t *testing.T) {
	root := t.TempDir()
	runServer(t, root, "127.0.0.1:0", config.ModeManaged)
	files, err := filepath.Glob(filepath.Join(root, "*.token"))
	require.NoError(t, err)
	assert.Empty(t, files)
}

// TestReadServerToken: a server without a file, or one addressed by name, has
// no token.
func TestReadServerToken(t *testing.T) {
	root := t.TempDir()
	path := config.ServerTokenPath(root, netip.MustParseAddrPort("[::1]:2046"))
	assert.Equal(t, "server-__1-2046.token", filepath.Base(path))
	require.NoError(t, os.WriteFile(path, []byte("tok\n"), 0o600))
	for addr, want := range map[string]string{"[::1]:2046": "tok", "127.0.0.1:2046": "", "localhost:2046": "", "": ""} {
		token, _ := ReadServerToken(root, addr)
		assert.Equal(t, want, token, addr)
	}
}
