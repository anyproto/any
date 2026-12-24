package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/config"
	"github.com/anyproto/any/internal/server"
)

// TestMain keeps the commands under test off the user's data dir: each one
// looks there for the token of the server it calls.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "any-cli-test")
	if err != nil {
		panic(err)
	}
	for _, name := range []string{"ANY_TOKEN", "ANY_CONTROL_TOKEN", "ANY_ACCOUNT", "ANY_MODE"} {
		os.Unsetenv(name)
	}
	os.Setenv("ANY_DATA_DIR", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

const testControlToken = "the-control-token"

// startServer runs a whole server that requires tokens over root, offline,
// until the test ends.
func startServer(t *testing.T, root, mode string) (addr string) {
	t.Helper()
	cfg := config.Defaults()
	cfg.DataDir, cfg.Listen.Addr, cfg.Mode = root, "127.0.0.1:0", mode
	cfg.Network.Nodeconf = string(config.NodeconfPlaceholder())
	cfg.Index.Enabled, cfg.P2P.Enabled = false, new(bool)
	cfg.Auth.RequireTokens = true
	ctx, cancel := context.WithCancel(context.Background())
	ready, done := make(chan string, 1), make(chan error, 1)
	go func() {
		done <- server.RunWith(ctx, cfg, server.RunOptions{ControlToken: testControlToken, Ready: func(addr string) { ready <- addr }})
	}()
	select {
	case addr = <-ready:
	case err := <-done:
		require.NoError(t, err, "the server did not start")
	}
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
	})
	// The server announces itself on stdout, which runCLI replaces: wait
	// until it serves.
	resp, err := http.Get("http://" + addr + "/v1/health")
	require.NoError(t, err)
	resp.Body.Close()
	return addr
}

// runJSON runs a command that prints a JSON reply. A name that is no
// command prints the help and exits 0.
func runJSON(t *testing.T, addr string, args ...string) (string, error) {
	t.Helper()
	out, err := runCLI(t, addr, args...)
	if err == nil {
		require.True(t, json.Valid([]byte(out)), "%v printed %q", args, out)
	}
	return out, err
}

// TestCLI_StandaloneServerToken: with tokens required the CLI needs nothing
// but the data dir of a standalone server, before an account is open too.
func TestCLI_StandaloneServerToken(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ANY_DATA_DIR", root)
	addr := startServer(t, root, config.ModeStandalone)

	out, err := runJSON(t, addr, "status")
	require.NoError(t, err)
	assert.Contains(t, out, "networkId", "the reply for a caller with a token")

	_, err = runJSON(t, addr, "auth", "login")
	require.NoError(t, err)
	for _, args := range [][]string{{"account"}, {"devices", "list"}, {"auth", "status"}, {"local-discovery", "off"}} {
		_, err = runJSON(t, addr, args...)
		assert.NoError(t, err, args)
	}
	// Without --addr the CLI finds the server, and its token, by the data dir.
	require.Equal(t, addr, discoverAddr())
	named, err := runJSON(t, addr, "account")
	require.NoError(t, err)
	found, err := runJSON(t, "", "account")
	require.NoError(t, err)
	assert.Equal(t, named, found)

	out, err = runJSON(t, addr, "token", "create", "bao", "--tied-to-account")
	require.NoError(t, err)
	var made api.TokenResponse
	require.NoError(t, json.Unmarshal([]byte(out), &made))
	require.NotEmpty(t, made.Token)

	// A token the user names wins over the file, and is what it is.
	t.Setenv("ANY_TOKEN", made.Token)
	_, err = runJSON(t, addr, "devices", "list")
	assert.NoError(t, err)
	_, err = runJSON(t, addr, "token", "create", "another")
	assert.ErrorContains(t, err, "token.forbidden")
	_, err = runJSON(t, addr, "devices", "list", "--api-token", "a-wrong-token")
	require.ErrorContains(t, err, "token.invalid")
	assert.NotContains(t, err.Error(), "a-wrong-token")
	assert.Equal(t, 1, exitCode(err))

	// The data dir of another server has no token for this one.
	t.Setenv("ANY_TOKEN", "")
	t.Setenv("ANY_DATA_DIR", t.TempDir())
	_, err = runJSON(t, addr, "devices", "list")
	assert.ErrorContains(t, err, "token.invalid")
	out, err = runJSON(t, addr, "status")
	require.NoError(t, err)
	assert.NotContains(t, out, "account", "the reply for any caller")
	assert.Contains(t, out, `"tokensRequired": true`)
}

// TestCLI_Keys: `any key` makes, lists, changes and revokes a key, and the
// CLI works with one in its space only.
func TestCLI_Keys(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ANY_DATA_DIR", root)
	addr := startServer(t, root, config.ModeStandalone)
	_, err := runJSON(t, addr, "auth", "login")
	require.NoError(t, err)
	newSpace := func() string {
		var made api.SpaceInfo
		out, err := runJSON(t, addr, "space", "create", "--name", "a space")
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal([]byte(out), &made))
		return made.Id
	}
	own, other := newSpace(), newSpace()

	_, err = runCLI(t, addr, "key", "create", "a tool", "--space", own)
	assert.ErrorContains(t, err, own+"=read")
	out, err := runJSON(t, addr, "key", "create", "a tool", "--app", "any-agents", "--space", own+"=write", "--space", other+"=read")
	require.NoError(t, err)
	var made api.KeyCreateResponse
	require.NoError(t, json.Unmarshal([]byte(out), &made))
	assert.Equal(t, "any-agents", made.App)
	assert.Equal(t, []api.KeySpace{{SpaceId: own, Access: "write"}, {SpaceId: other, Access: "read"}}, made.Spaces)

	_, err = runCLI(t, addr, "key", "change", made.Id, "a tool")
	assert.ErrorContains(t, err, "at least one of the flags")
	_, err = runJSON(t, addr, "key", "change", made.Id, "renamed", "--space", own+"=read")
	require.NoError(t, err)
	out, err = runJSON(t, addr, "key", "list")
	require.NoError(t, err)
	assert.Contains(t, out, `"renamed"`)
	assert.NotContains(t, out, made.Key)

	t.Setenv("ANY_TOKEN", made.Key)
	_, err = runJSON(t, addr, "space", "get", own)
	assert.NoError(t, err)
	_, err = runJSON(t, addr, "space", "get", other)
	assert.ErrorContains(t, err, "token.forbidden")
	_, err = runJSON(t, addr, "key", "list")
	assert.ErrorContains(t, err, "token.forbidden")
	t.Setenv("ANY_TOKEN", "")
	_, err = runCLI(t, addr, "key", "revoke", made.Id)
	require.NoError(t, err)
	t.Setenv("ANY_TOKEN", made.Key)
	_, err = runJSON(t, addr, "space", "get", own)
	assert.ErrorContains(t, err, "token.invalid")

	t.Setenv("ANY_TOKEN", "")
	out, err = runJSON(t, addr, "key", "create", "anyrt", "--full-access")
	require.NoError(t, err)
	made = api.KeyCreateResponse{}
	require.NoError(t, json.Unmarshal([]byte(out), &made))
	assert.True(t, made.FullAccess)
	_, err = runJSON(t, addr, "key", "create", "reader", "--all-spaces", "read")
	require.NoError(t, err)
	t.Setenv("ANY_TOKEN", made.Key)
	_, err = runJSON(t, addr, "devices", "list")
	assert.NoError(t, err)
}

// TestCLI_ManagedServer: the control token creates the token that the
// commands on the account's data then use.
func TestCLI_ManagedServer(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ANY_DATA_DIR", root)
	addr := startServer(t, root, config.ModeManaged)

	_, err := runJSON(t, addr, "token", "create", "cli")
	require.ErrorContains(t, err, "control.forbidden")
	t.Setenv("ANY_CONTROL_TOKEN", testControlToken)
	_, err = runJSON(t, addr, "auth", "login")
	require.NoError(t, err)
	_, err = runJSON(t, addr, "devices", "list")
	require.ErrorContains(t, err, "token.invalid")

	out, err := runJSON(t, addr, "token", "create", "cli")
	require.NoError(t, err)
	var made api.TokenResponse
	require.NoError(t, json.Unmarshal([]byte(out), &made))
	t.Setenv("ANY_TOKEN", made.Token)
	_, err = runJSON(t, addr, "devices", "list")
	assert.NoError(t, err)
	_, err = runCLI(t, addr, "auth", "logout") // prints nothing
	assert.NoError(t, err, "both tokens at once")
}

// authServer sends the Authorization header and the body of each call to
// calls, and refuses them with the given code; an empty one means success.
func authServer(t *testing.T, code string) (addr string, calls chan string) {
	calls = make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		calls <- strings.TrimSpace(r.Header.Get("Authorization") + " " + string(body))
		w.Header().Set("Content-Type", "application/json")
		if code != "" {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprintf(w, `{"error":{"code":%q,"message":"refused"}}`, code)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://"), calls
}

// TestCLI_RefusedFileToken: a killed server leaves its token file, and the
// error for the token names it. A token the user chose is no file's.
func TestCLI_RefusedFileToken(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ANY_DATA_DIR", root)
	addr, calls := authServer(t, "token.invalid")
	file := config.ServerTokenPath(root, netip.MustParseAddrPort(addr))
	require.NoError(t, os.WriteFile(file, []byte("the-dead-one\n"), 0o600))
	refused := func() string {
		_, err := runCLI(t, addr, "devices", "list")
		require.ErrorContains(t, err, "token.invalid")
		assert.Equal(t, 1, exitCode(nameTokenFile(err)))
		return nameTokenFile(err).Error()
	}

	message := refused()
	assert.Contains(t, message, file)
	assert.NotContains(t, message, "the-dead-one")
	assert.Equal(t, "Bearer the-dead-one", <-calls)
	t.Setenv("ANY_TOKEN", "mine")
	assert.NotContains(t, refused(), file)
	assert.Equal(t, "Bearer mine", <-calls)
}

// TestCLI_TwoTokens: the commands with a --token of their own take the
// caller's token beside it.
func TestCLI_TwoTokens(t *testing.T) {
	addr, calls := authServer(t, "")
	for _, args := range [][]string{
		{"join", "--token", "the-invite"},
		{"push", "token", "set", "--platform", "ios", "--token", "the-device"},
	} {
		for _, line := range [][]string{append([]string{"--api-token", "mine"}, args...), append(args, "--api-token", "mine")} {
			_, err := runCLI(t, addr, line...)
			require.NoError(t, err, line)
			call := <-calls
			assert.True(t, strings.HasPrefix(call, "Bearer mine {"), call)
			assert.Contains(t, call, `"the-`, line)
		}
	}
	_, err := runCLI(t, addr, "status", "--token", "mine")
	assert.ErrorContains(t, err, "unknown flag")
}

// TestTokenFlagsHidden: the help never prints a token from the environment.
func TestTokenFlagsHidden(t *testing.T) {
	t.Setenv("ANY_TOKEN", "secret-app-token")
	t.Setenv("ANY_CONTROL_TOKEN", "secret-control-token")
	root := newRootCmd()
	var out strings.Builder
	root.SetOut(&out)
	root.SetArgs([]string{"token", "create", "--help"})
	require.NoError(t, root.Execute())
	assert.Contains(t, out.String(), "--api-token")
	assert.NotContains(t, out.String(), "secret-")
}
