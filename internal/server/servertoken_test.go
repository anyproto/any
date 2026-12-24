package server

import (
	"context"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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

func tokenFile(root, addr string) string {
	return config.ServerTokenPath(root, netip.MustParseAddrPort(addr))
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
	tokenOne, fileOne := ReadServerToken(root, one), tokenFile(root, one)
	tokenTwo, fileTwo := ReadServerToken(root, two), tokenFile(root, two)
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
	old := ReadServerToken(root, addr)
	stop()
	require.NoError(t, os.WriteFile(tokenFile(root, addr), []byte(old+"\n"), 0o600))

	runServer(t, root, addr, config.ModeStandalone)
	token := ReadServerToken(root, addr)
	assert.NotEqual(t, old, token)
	status, _ := callServer(t, http.MethodGet, addr, "/v1/auth", token)
	assert.Equal(t, http.StatusOK, status)
	status, _ = callServer(t, http.MethodGet, addr, "/v1/auth", old)
	assert.Equal(t, http.StatusUnauthorized, status, "the token before")
}

// TestServerToken_Managed: a managed server leaves no token, and takes away
// the one of a killed standalone server at its address.
func TestServerToken_Managed(t *testing.T) {
	root := t.TempDir()
	addr, stop := runServer(t, root, "127.0.0.1:0", config.ModeStandalone)
	stop()
	require.NoError(t, os.WriteFile(tokenFile(root, addr), []byte("old\n"), 0o600))

	runServer(t, root, addr, config.ModeManaged)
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
		assert.Equal(t, want, ReadServerToken(root, addr), addr)
	}
}
