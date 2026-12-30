//go:build gomobile

// These tests cover the gomobile bind shim's thin forwarders over
// internal/embedded. Because mobile.go carries `//go:build android ||
// gomobile`, this suite compiles and runs ONLY under `-tags gomobile`; a
// default-tag `go test ./mobile/...` builds nothing here (a false green).
// Run it with: go test -tags gomobile ./mobile/android/ -race
package mobile

import (
	"encoding/json"
	"net"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/config"
	"github.com/anyproto/any/internal/embedded"
)

const loopbackEphemeral = "127.0.0.1:0" // OS-assigned free port

// nodeconfFixture is the in-repo sanitized placeholder
// (internal/config/nodeconf-placeholder.yml). It boots + binds but joins
// no network — exactly what these forwarder tests need. Passed
// explicitly: an empty Network falls through to the embedded PRODUCTION
// default, which tests must never join.
func nodeconfFixture(t *testing.T) string {
	t.Helper()
	raw := config.NodeconfPlaceholder()
	if len(raw) == 0 {
		t.Fatal("nodeconf fixture is empty")
	}
	return string(raw)
}

// reset clears the process-global embedded singleton between tests via the
// shim's own surface so a failed test can't poison the next. Stop() drains
// gracefully; safe when nothing is running.
func reset(t *testing.T) {
	t.Helper()
	if err := Stop(); err != nil {
		t.Fatalf("reset Stop: %v", err)
	}
}

// TestStartAddressStop proves Start binds (Address reports the bound
// host:port), and Stop clears it.
func TestStartAddressStop(t *testing.T) {
	reset(t)
	defer reset(t)

	if err := Start(t.TempDir(), loopbackEphemeral, nodeconfFixture(t)); err != nil {
		t.Fatalf("Start: %v", err)
	}

	addr := Address()
	if addr == "" {
		t.Fatal("Address() empty after a successful Start")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("Address() %q not parseable: %v", addr, err)
	}
	if host == "" || port == "" || port == "0" {
		t.Fatalf("Address() %q did not resolve to a bound host:port", addr)
	}

	if err := Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if got := Address(); got != "" {
		t.Fatalf("Address() = %q after Stop, want empty", got)
	}
}

// No empty-nodeconf case here: "" is now a valid input that selects the
// embedded production conf, and starting on it would join production.
// The fall-through is asserted in internal/embedded (assembleConfig) and
// internal/config (LoadNodeconf).

// TestDoubleStartIsError proves a second Start while one is running is
// rejected (the core's already-running guard, surfaced as an error).
func TestDoubleStartIsError(t *testing.T) {
	reset(t)
	defer reset(t)

	if err := Start(t.TempDir(), loopbackEphemeral, nodeconfFixture(t)); err != nil {
		t.Fatalf("first Start: %v", err)
	}
	if err := Start(t.TempDir(), loopbackEphemeral, nodeconfFixture(t)); err == nil {
		t.Fatal("second Start returned nil, want already-running error")
	}
}

// TestStartWithResult proves the typed start: the bound address on
// success, and embedded.Code's code with a message on each failure the
// shim can produce without an account on disk.
func TestStartWithResult(t *testing.T) {
	reset(t)
	defer reset(t)
	nodeconf := nodeconfFixture(t)
	startRes := func(dataDir, mode string) *StartResult {
		return StartWithResult(dataDir, loopbackEphemeral, nodeconf, "", "", mode, "")
	}

	emptyDir := startRes("", "")
	require.Equal(t, embedded.CodeBadDataDir, emptyDir.Code)
	assert.NotEmpty(t, emptyDir.Message)
	assert.Empty(t, emptyDir.Address)
	assert.Zero(t, emptyDir.ListenerGeneration)

	noTok := startRes(t.TempDir(), "managed")
	require.Equal(t, embedded.CodeBadOptions, noTok.Code)
	assert.NotEmpty(t, noTok.Message)
	assert.Empty(t, noTok.Address)
	assert.Zero(t, noTok.ListenerGeneration)

	res := startRes(t.TempDir(), "")
	require.Equal(t, embedded.CodeOK, res.Code)
	assert.Empty(t, res.Message)
	assert.Equal(t, int64(1), res.ListenerGeneration)
	assert.NotEmpty(t, res.Address)
	assert.Equal(t, Address(), res.Address)

	second := startRes(t.TempDir(), "")
	require.Equal(t, embedded.CodeAlreadyRunning, second.Code)
	assert.NotEmpty(t, second.Message)
	assert.Empty(t, second.Address)
	assert.Zero(t, second.ListenerGeneration)
}

func TestSetDeviceState(t *testing.T) {
	reset(t)
	defer reset(t)

	assert.Equal(t, int32(0), DeviceBackground)
	assert.Equal(t, int32(1), DeviceForeground)

	res := SetDeviceState(DeviceForeground)
	require.Equal(t, embedded.CodeNotRunning, res.Code)
	assert.Empty(t, res.Address)
	assert.Zero(t, res.ListenerGeneration)
	assert.NotEmpty(t, res.Message)

	bad := SetDeviceState(99)
	require.Equal(t, embedded.CodeBadOptions, bad.Code)
	assert.Empty(t, bad.Address)
	assert.Zero(t, bad.ListenerGeneration)
	assert.NotEmpty(t, bad.Message)

	started := StartWithResult(t.TempDir(), loopbackEphemeral, nodeconfFixture(t), "", "", "", "")
	require.Equal(t, embedded.CodeOK, started.Code)
	assert.Equal(t, int64(1), started.ListenerGeneration)

	for _, state := range []int32{DeviceBackground, DeviceForeground} {
		got := SetDeviceState(state)
		require.Equal(t, embedded.CodeOK, got.Code)
		assert.Equal(t, started.Address, got.Address)
		assert.Equal(t, int64(1), got.ListenerGeneration)
		assert.Empty(t, got.Message)
	}

	require.NoError(t, Stop())
	afterStop := SetDeviceState(DeviceBackground)
	assert.Equal(t, embedded.CodeNotRunning, afterStop.Code)
	assert.Zero(t, afterStop.ListenerGeneration)
	// Restore process-global device state to foreground for subsequent tests.
	restore := SetDeviceState(DeviceForeground)
	assert.Equal(t, embedded.CodeNotRunning, restore.Code)
}

// TestStartWithTokens: the last argument reaches the server.
func TestStartWithTokens(t *testing.T) {
	reset(t)
	defer reset(t)
	for required, want := range map[bool]int{false: http.StatusOK, true: http.StatusUnauthorized} {
		res := StartWithTokens(t.TempDir(), loopbackEphemeral, nodeconfFixture(t), "", "", "managed", "tok", required)
		require.Equal(t, embedded.CodeOK, res.Code, res.Message)
		resp, err := http.Get("http://" + res.Address + "/v1/auth")
		require.NoError(t, err)
		resp.Body.Close()
		assert.Equal(t, want, resp.StatusCode, "requireTokens: %t", required)
		require.NoError(t, Stop())
	}
}

// TestStopNow proves the hard-stop forwarder tears the server down: after
// StopNow the address is cleared and a fresh Start succeeds (the core's
// drain channel serializes the restart on the same data dir).
func TestStopNow(t *testing.T) {
	reset(t)
	defer reset(t)

	dataDir := t.TempDir()
	nodeconf := nodeconfFixture(t)

	if err := Start(dataDir, loopbackEphemeral, nodeconf); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if Address() == "" {
		t.Fatal("Address() empty after Start")
	}

	StopNow()
	if got := Address(); got != "" {
		t.Fatalf("Address() = %q after StopNow, want empty", got)
	}

	// A fresh Start on the same data dir must succeed once the prior
	// hard-stop's drain completes (the core waits on it internally).
	if err := Start(dataDir, loopbackEphemeral, nodeconf); err != nil {
		t.Fatalf("Start after StopNow: %v", err)
	}
}

// TestVersionNonEmpty proves the Version forwarder returns the
// build-stamped string (never empty).
func TestVersionNonEmpty(t *testing.T) {
	if Version() == "" {
		t.Fatal("Version() returned empty string")
	}
}

// TestStopWhenNotRunning proves Stop is a safe no-op when nothing is
// running (the shim must not error on a stop-before-start).
func TestStopWhenNotRunning(t *testing.T) {
	reset(t)
	if err := Stop(); err != nil {
		t.Fatalf("Stop with no server running: %v", err)
	}
}

func TestStartWithOptions(t *testing.T) {
	reset(t)
	defer reset(t)

	nilRes := StartWithOptions(nil)
	require.Equal(t, embedded.CodeBadOptions, nilRes.Code)
	assert.NotEmpty(t, nilRes.Message)

	for _, badGlobal := range []int32{-2, 2, 99} {
		res := StartWithOptions(&StartOptions{
			DataDir:      t.TempDir(),
			ListenAddr:   loopbackEphemeral,
			NodeconfYAML: nodeconfFixture(t),
			GlobalP2P:    badGlobal,
		})
		require.Equal(t, embedded.CodeBadOptions, res.Code, "GlobalP2P=%d", badGlobal)
		assert.NotEmpty(t, res.Message)
	}

	for _, badRelay := range []string{"http://relay.example.com", "not-a-url"} {
		res := StartWithOptions(&StartOptions{
			DataDir:      t.TempDir(),
			ListenAddr:   loopbackEphemeral,
			NodeconfYAML: nodeconfFixture(t),
			RelayUrls:    badRelay,
		})
		require.Equal(t, embedded.CodeBadOptions, res.Code, "RelayUrls=%q", badRelay)
		assert.NotEmpty(t, res.Message)
	}

	// Staging/custom nodeconf with explicit relays and GlobalP2PDisabled keeps
	// pairing enabled in GET /v1/auth capabilities.
	res := StartWithOptions(&StartOptions{
		DataDir:      t.TempDir(),
		ListenAddr:   loopbackEphemeral,
		NodeconfYAML: nodeconfFixture(t),
		RelayUrls:    "https://relay.example.com",
		GlobalP2P:    GlobalP2PDisabled,
	})
	require.Equal(t, embedded.CodeOK, res.Code, res.Message)
	resp, err := http.Get("http://" + res.Address + "/v1/auth")
	require.NoError(t, err)
	var status api.AuthStatusResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&status))
	resp.Body.Close()
	assert.True(t, status.Capabilities.Pair)
	require.NoError(t, Stop())

	// GlobalP2PEnabled on custom network without relays is rejected up front.
	noRelays := StartWithOptions(&StartOptions{
		DataDir:      t.TempDir(),
		ListenAddr:   loopbackEphemeral,
		NodeconfYAML: nodeconfFixture(t),
		GlobalP2P:    GlobalP2PEnabled,
	})
	require.Equal(t, embedded.CodeBadOptions, noRelays.Code)
	assert.NotEmpty(t, noRelays.Message)

	// StartOptions.String must redact ControlToken.
	s := (&StartOptions{
		DataDir:      "/d",
		ListenAddr:   loopbackEphemeral,
		Mode:         "managed",
		ControlToken: "super-secret-control-token",
		RelayUrls:    "https://relay.example.com",
	}).String()
	assert.NotContains(t, s, "super-secret-control-token")
	assert.Contains(t, s, "[REDACTED]")
	assert.Equal(t, "<nil>", (*StartOptions)(nil).String())

	// GlobalP2PEnabled and GlobalP2PDefault with RequireTokens boot cleanly.
	for _, g := range []int32{GlobalP2PDefault, GlobalP2PEnabled} {
		res = StartWithOptions(&StartOptions{
			DataDir:       t.TempDir(),
			ListenAddr:    loopbackEphemeral,
			NodeconfYAML:  nodeconfFixture(t),
			RelayUrls:     "https://relay.example.com",
			Mode:          "managed",
			ControlToken:  "tok",
			GlobalP2P:     g,
			RequireTokens: true,
		})
		require.Equal(t, embedded.CodeOK, res.Code, "GlobalP2P=%d: %s", g, res.Message)
		resp, err := http.Get("http://" + res.Address + "/v1/auth")
		require.NoError(t, err)
		resp.Body.Close()
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		require.NoError(t, Stop())
	}
}
