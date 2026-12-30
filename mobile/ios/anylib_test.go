package main

// Host-build tests for the c-archive shim. They exercise the plain Go
// funcs (startEngine / setDeviceState / stopEngine / dumpGoroutines /
// copyBounded) — the //export AnyLibStart / AnyLibStartWithMode /
// AnyLibSetDeviceState / AnyLibStop / AnyLibStopNow / AnyLibTrim /
// AnyLibDumpGoroutines / AnyLibVersion wrappers cannot be called
// from `go test` (that's the accepted seam, exercised by the Swift app),
// and neither can anything typed in terms of C, since cgo is not
// permitted in a _test.go file. The package imports "C", but a plain
// _test.go in the same package still compiles under cgo as long as it
// doesn't reference C itself.
//
// The deep lifecycle behaviour (double-start, restart, goroutine/listener
// leak under -race, GOMEMLIMIT) is owned and tested once by
// internal/embedded; here we only assert the shim's own three jobs: report
// the bound address on success, return the core's start code on failure
// (embedded.Code, tested in internal/embedded), and never overrun a
// fixed-size C buffer.

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/config"
	"github.com/anyproto/any/internal/embedded"
)

const loopbackEphemeral = "127.0.0.1:0" // OS-assigned free port

// addressLen / messageLen mirror the C buffer sizes in the
// AnyLibStartResult typedef. The truncation tests run copyBounded at
// exactly these widths so a change to the typedef that isn't mirrored
// here shows up as a stale constant rather than a silent gap.
const (
	addressLen = 64
	messageLen = 512
)

// nodeconfFixture is the in-repo sanitized placeholder
// (internal/config/nodeconf-placeholder.yml). It boots + binds but joins
// no network — exactly what this lifecycle test needs. Passed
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

// cleanupEngine guarantees the process-global embedded singleton is torn
// down after a test that started it, so a leftover engine can't poison the
// next test (the embedded state is process-global).
func cleanupEngine(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { stopEngine(false) })
}

// start boots with push off — the arguments every lifecycle test shares.
func start(t *testing.T, dataDir string) startResult {
	t.Helper()
	return startEngine(embedded.Options{DataDir: dataDir, ListenAddr: loopbackEphemeral, NodeconfYAML: nodeconfFixture(t)})
}

// startMode is start in a new data dir, with a mode and its control token.
func startMode(t *testing.T, mode, controlToken string, requireTokens bool) startResult {
	t.Helper()
	return startEngine(embedded.Options{
		DataDir: t.TempDir(), ListenAddr: loopbackEphemeral, NodeconfYAML: nodeconfFixture(t),
		Mode: mode, ControlToken: controlToken, RequireTokens: requireTokens,
	})
}

// dialAddr asserts the address is bound and reachable: a TCP dial
// succeeds. It closes the connection immediately.
func dialAddr(t *testing.T, addr string) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial bound address %q: %v", addr, err)
	}
	conn.Close()
}

// TestStartEngine_SuccessFillsAddress asserts the shim's success path:
// code 0, `address` carrying the bound ephemeral host:port, and `message`
// EMPTY. The empty message is half the contract — the host reads a
// non-empty message as "something went wrong", so a success that leaked
// text would surface a phantom error.
func TestStartEngine_SuccessFillsAddress(t *testing.T) {
	cleanupEngine(t)

	res := start(t, t.TempDir())
	if res.code != embedded.CodeOK {
		t.Fatalf("startEngine: code %d (%q), want embedded.CodeOK (%d)", res.code, res.message, embedded.CodeOK)
	}
	if res.address == "" {
		t.Fatal("startEngine: empty address on success")
	}
	if res.message != "" {
		t.Fatalf("startEngine: message %q on success, want empty", res.message)
	}
	assert.Equal(t, int64(1), res.listenerGeneration)

	// The reported address is the engine's actually-bound one.
	if got := embedded.Address(); got != res.address {
		t.Fatalf("Address()=%q, startEngine returned %q — mismatch", got, res.address)
	}

	// It is bound: a dial succeeds.
	dialAddr(t, res.address)

	stopEngine(true)

	// After a graceful stop the singleton is cleared: Address() is empty.
	if addr := embedded.Address(); addr != "" {
		t.Fatalf("after stop: Address()=%q, want empty", addr)
	}
}

// TestStartEngine_BadOptions asserts the host-error code: a managed
// start without a control token, or an unknown mode, is refused as
// embedded.CodeBadOptions with an explanation — before any data dir work, so
// nothing is left running.
func TestStartEngine_BadOptions(t *testing.T) {
	cleanupEngine(t)

	for name, in := range map[string][2]string{
		"managed without token": {"managed", ""},
		"unknown mode":          {"hosted", "tok"},
	} {
		res := startMode(t, in[0], in[1], false)
		if res.code != embedded.CodeBadOptions {
			t.Fatalf("%s: code %d (%q), want embedded.CodeBadOptions (%d)", name, res.code, res.message, embedded.CodeBadOptions)
		}
		if res.message == "" || res.address != "" {
			t.Fatalf("%s: message %q address %q", name, res.message, res.address)
		}
		if addr := embedded.Address(); addr != "" {
			t.Fatalf("%s: engine left running at %s", name, addr)
		}
	}

	// A managed start with a token boots (unauthorized, as managed does).
	res := startMode(t, "managed", "tok", false)
	require.Equal(t, embedded.CodeOK, res.code, res.message)
	assert.Equal(t, int64(1), res.listenerGeneration)
	stopEngine(true)
}

// TestStartEngine_FailureFillsMessage asserts the mirror of the success
// case, and the reason this whole interface exists: a failure carries a
// non-empty explanation and no address. Driven through the bad-data-dir
// path because it fails deterministically without a live engine.
func TestStartEngine_FailureFillsMessage(t *testing.T) {
	cleanupEngine(t)

	res := start(t, "")
	if res.code != embedded.CodeBadDataDir {
		t.Fatalf("empty data dir: code %d, want embedded.CodeBadDataDir (%d)", res.code, embedded.CodeBadDataDir)
	}
	if res.message == "" {
		t.Fatal("empty data dir: empty message — the host has nothing to show the user")
	}
	if res.address != "" {
		t.Fatalf("empty data dir: address %q, want empty", res.address)
	}
	assert.Zero(t, res.listenerGeneration)
}

func TestSetDeviceState(t *testing.T) {
	cleanupEngine(t)

	notRunning := setDeviceState(1)
	require.Equal(t, embedded.CodeNotRunning, notRunning.code)
	assert.Empty(t, notRunning.address)
	assert.Zero(t, notRunning.listenerGeneration)
	assert.NotEmpty(t, notRunning.message)

	bad := setDeviceState(42)
	require.Equal(t, embedded.CodeBadOptions, bad.code)
	assert.Empty(t, bad.address)
	assert.Zero(t, bad.listenerGeneration)
	assert.NotEmpty(t, bad.message)

	started := start(t, t.TempDir())
	require.Equal(t, embedded.CodeOK, started.code)
	assert.Equal(t, int64(1), started.listenerGeneration)

	for _, state := range []int32{0, 1} {
		got := setDeviceState(state)
		require.Equal(t, embedded.CodeOK, got.code)
		assert.Equal(t, started.address, got.address)
		assert.Equal(t, int64(1), got.listenerGeneration)
		assert.Empty(t, got.message)
	}

	stopEngine(true)
	afterStop := setDeviceState(0)
	assert.Equal(t, embedded.CodeNotRunning, afterStop.code)
	assert.Zero(t, afterStop.listenerGeneration)
	// Restore process-global device state to foreground for subsequent tests.
	restore := setDeviceState(1)
	assert.Equal(t, embedded.CodeNotRunning, restore.code)
}

// TestStartEngine_AlreadyRunning asserts a second start while one is up
// maps embedded.ErrAlreadyRunning -> embedded.CodeAlreadyRunning.
func TestStartEngine_AlreadyRunning(t *testing.T) {
	cleanupEngine(t)

	if res := start(t, t.TempDir()); res.code != embedded.CodeOK {
		t.Fatalf("first start: code %d (%q), want embedded.CodeOK", res.code, res.message)
	}

	if res := start(t, t.TempDir()); res.code != embedded.CodeAlreadyRunning {
		t.Fatalf("second start: code %d, want embedded.CodeAlreadyRunning (%d)", res.code, embedded.CodeAlreadyRunning)
	}
}

// TestStartEngine_BadDataDir asserts the bad-data-dir paths map
// embedded.ErrBadDataDir -> embedded.CodeBadDataDir: an empty path, and a path
// whose parent is a file (so MkdirAll cannot create it). A non-empty
// nodeconf is supplied so the failure is genuinely the data dir, not a
// missing nodeconf.
func TestStartEngine_BadDataDir(t *testing.T) {
	cleanupEngine(t)

	if res := start(t, ""); res.code != embedded.CodeBadDataDir {
		t.Fatalf("empty data dir: code %d, want embedded.CodeBadDataDir (%d)", res.code, embedded.CodeBadDataDir)
	}

	// A regular file, then a path UNDER it — EnsureDataDir's MkdirAll must
	// fail because a file is in the way.
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	under := filepath.Join(file, "child")
	if res := start(t, under); res.code != embedded.CodeBadDataDir {
		t.Fatalf("data dir under a file: code %d, want embedded.CodeBadDataDir (%d)", res.code, embedded.CodeBadDataDir)
	}
}

// TestCopyBounded_FitsExactly asserts the ordinary case: a string that
// fits is copied whole and NUL-terminated right after it.
func TestCopyBounded_FitsExactly(t *testing.T) {
	dst := make([]byte, addressLen)
	copyBounded(dst, "127.0.0.1:53421")

	if got := cString(dst); got != "127.0.0.1:53421" {
		t.Fatalf("copyBounded = %q, want the address unchanged", got)
	}
}

// TestCopyBounded_EmptyString asserts an empty source still terminates
// the buffer — the success path writes "" into `message`, and a host
// reading an unterminated buffer would run into whatever follows.
func TestCopyBounded_EmptyString(t *testing.T) {
	dst := make([]byte, messageLen)
	for i := range dst {
		dst[i] = 'x' // poison, so a missing write is visible
	}
	copyBounded(dst, "")

	if dst[0] != 0 {
		t.Fatalf("copyBounded(\"\") left dst[0] = %q, want NUL", dst[0])
	}
}

// TestCopyBounded_TruncatesAndTerminates is the falsifying case for the
// fixed-size buffers: 600 ASCII bytes into the 512-byte `message`
// buffer. It must keep the first 511 and put the NUL at index 511 — one
// byte further and it writes outside the C struct field.
func TestCopyBounded_TruncatesAndTerminates(t *testing.T) {
	const input = 600 // > messageLen, the whole point

	dst := make([]byte, messageLen)
	copyBounded(dst, strings.Repeat("a", input))

	if dst[messageLen-1] != 0 {
		t.Fatalf("dst[%d] = %q, want NUL at the boundary", messageLen-1, dst[messageLen-1])
	}
	if got := cString(dst); got != strings.Repeat("a", messageLen-1) {
		t.Fatalf("truncated to %d bytes, want %d", len(got), messageLen-1)
	}
}

// TestCopyBounded_TruncatesOnRuneBoundary is the sharper falsifying
// case, and the input is chosen so a byte-exact truncation FAILS it: 510
// ASCII bytes followed by an em dash (U+2014, 3 bytes). The 511-byte cut
// lands one byte into that em dash. Splitting it would hand Swift a
// half-encoded rune, which String(validatingCString:) rejects outright —
// so the whole rune has to go.
//
// The input is not hypothetical: the engine's error messages carry em
// dashes, and they are what lands in this buffer.
func TestCopyBounded_TruncatesOnRuneBoundary(t *testing.T) {
	const emDash = "—" // 3 bytes; the byte cut lands inside it
	input := strings.Repeat("a", messageLen-2) + emDash + "tail"

	dst := make([]byte, messageLen)
	copyBounded(dst, input)

	got := cString(dst)
	if dst[len(got)] != 0 {
		t.Fatalf("no NUL after the %d copied bytes", len(got))
	}
	if !utf8.ValidString(got) {
		t.Fatalf("copyBounded produced invalid UTF-8: %q", got)
	}
	if want := strings.Repeat("a", messageLen-2); got != want {
		t.Fatalf("copyBounded = %d bytes ending %q, want the %d ASCII bytes with the em dash dropped whole",
			len(got), got[len(got)-1:], len(want))
	}
}

// cString reads dst up to its first NUL, the way the C caller does. A
// buffer with no NUL at all comes back whole, so a missing terminator
// shows up as an over-long result rather than a panic.
func cString(dst []byte) string {
	if i := bytes.IndexByte(dst, 0); i >= 0 {
		return string(dst[:i])
	}
	return string(dst)
}

func TestDumpGoroutines_Codes(t *testing.T) {
	if code := dumpGoroutines(filepath.Join(t.TempDir(), "g.txt")); code != 0 {
		t.Fatalf("dump into a temp dir: code %d, want 0", code)
	}
	if code := dumpGoroutines(filepath.Join(t.TempDir(), "missing", "g.txt")); code != 1 {
		t.Fatalf("dump into a missing dir: code %d, want 1", code)
	}
}

// TestStartEngine_RequireTokens: the option reaches the engine.
func TestStartEngine_RequireTokens(t *testing.T) {
	cleanupEngine(t)
	for required, want := range map[bool]int{false: http.StatusOK, true: http.StatusUnauthorized} {
		res := startMode(t, "managed", "tok", required)
		require.Equal(t, embedded.CodeOK, res.code, res.message)
		resp, err := http.Get("http://" + res.address + "/v1/auth")
		require.NoError(t, err)
		resp.Body.Close()
		assert.Equal(t, want, resp.StatusCode, "requireTokens: %t", required)
		stopEngine(true)
	}
}

func TestStartEngineWithOptions(t *testing.T) {
	cleanupEngine(t)

	nilRes := startEngineWithOptions(nil)
	require.Equal(t, embedded.CodeBadOptions, nilRes.code)
	assert.NotEmpty(t, nilRes.message)

	for _, badGlobal := range []int32{-2, 2, 99} {
		res := startEngineWithOptions(&startOptions{
			dataDir:      t.TempDir(),
			listenAddr:   loopbackEphemeral,
			nodeconfYAML: nodeconfFixture(t),
			globalP2P:    badGlobal,
		})
		require.Equal(t, embedded.CodeBadOptions, res.code, "globalP2P=%d", badGlobal)
		assert.NotEmpty(t, res.message)
	}

	for _, badRelay := range []string{"http://relay.example.com", "not-a-url"} {
		res := startEngineWithOptions(&startOptions{
			dataDir:      t.TempDir(),
			listenAddr:   loopbackEphemeral,
			nodeconfYAML: nodeconfFixture(t),
			relayUrls:    badRelay,
		})
		require.Equal(t, embedded.CodeBadOptions, res.code, "relayUrls=%q", badRelay)
		assert.NotEmpty(t, res.message)
	}

	// Custom nodeconf with explicit relays and globalP2P=-1 keeps pairing enabled.
	res := startEngineWithOptions(&startOptions{
		dataDir:      t.TempDir(),
		listenAddr:   loopbackEphemeral,
		nodeconfYAML: nodeconfFixture(t),
		relayUrls:    "https://relay.example.com",
		globalP2P:    -1,
	})
	require.Equal(t, embedded.CodeOK, res.code, res.message)
	resp, err := http.Get("http://" + res.address + "/v1/auth")
	require.NoError(t, err)
	var status api.AuthStatusResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&status))
	resp.Body.Close()
	assert.True(t, status.Capabilities.Pair)
	stopEngine(true)

	// globalP2P=1 on custom network without relays is rejected up front.
	noRelays := startEngineWithOptions(&startOptions{
		dataDir:      t.TempDir(),
		listenAddr:   loopbackEphemeral,
		nodeconfYAML: nodeconfFixture(t),
		globalP2P:    1,
	})
	require.Equal(t, embedded.CodeBadOptions, noRelays.code)
	assert.NotEmpty(t, noRelays.message)

	// globalP2P 0 and 1 with requireTokens boot cleanly.
	for _, g := range []int32{0, 1} {
		res = startEngineWithOptions(&startOptions{
			dataDir:       t.TempDir(),
			listenAddr:    loopbackEphemeral,
			nodeconfYAML:  nodeconfFixture(t),
			relayUrls:     "https://relay.example.com",
			mode:          "managed",
			controlToken:  "tok",
			globalP2P:     g,
			requireTokens: true,
		})
		require.Equal(t, embedded.CodeOK, res.code, "globalP2P=%d: %s", g, res.message)
		resp, err := http.Get("http://" + res.address + "/v1/auth")
		require.NoError(t, err)
		resp.Body.Close()
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		stopEngine(true)
	}
}

func TestAnyLibStartWithOptions_CArchiveABI(t *testing.T) {
	if testing.Short() {
		t.Skip("c-archive build skipped in -short mode")
	}
	ccOut, err := exec.Command("go", "env", "CC").Output()
	require.NoError(t, err)
	cc := strings.TrimSpace(string(ccOut))
	if cc == "" {
		t.Skip("no C compiler configured in go env CC")
	}
	if _, err := exec.LookPath(strings.Fields(cc)[0]); err != nil {
		t.Skipf("C compiler %q not available: %v", cc, err)
	}

	tmp := t.TempDir()
	libPath := filepath.Join(tmp, "libany.a")
	buildCmd := exec.Command("go", "build", "-tags", "mobile", "-buildmode=c-archive", "-o", libPath, ".")
	buildOut, err := buildCmd.CombinedOutput()
	require.NoError(t, err, "build c-archive failed:\n%s", buildOut)

	callerSrc := filepath.Join(tmp, "caller.c")
	const cCode = `#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "libany.h"

_Static_assert(sizeof(const char*) != 8 || sizeof(AnyLibStartOptions) == 72, "unexpected 64-bit AnyLibStartOptions size");

static int expect_code(const char* name, AnyLibStartResult r, int32_t want) {
    if (r.code != want) {
        fprintf(stderr, "%s: got code=%d want=%d addr=%s msg=%s\n", name, r.code, want, r.address, r.message);
        return 1;
    }
    return 0;
}

int main(int argc, char** argv) {
    if (argc < 3) {
        fprintf(stderr, "usage: caller <dataDir> <nodeconfYAML>\n");
        return 2;
    }
    if (expect_code("NULL opts", AnyLibStartWithOptions(NULL), 5)) return 1;

    AnyLibStartOptions o;
    memset(&o, 0, sizeof o);
    o.dataDir = argv[1];
    o.listenAddr = "127.0.0.1:0";
    o.nodeconfYAML = argv[2];

    o.globalP2P = 7;
    if (expect_code("globalP2P=7", AnyLibStartWithOptions(&o), 5)) return 1;

    o.globalP2P = -1;
    o.relayUrls = "http://r.example.com";
    if (expect_code("http relay", AnyLibStartWithOptions(&o), 5)) return 1;

    o.globalP2P = 1;
    o.relayUrls = NULL;
    if (expect_code("globalP2P=1 no relays", AnyLibStartWithOptions(&o), 5)) return 1;

    o.globalP2P = -1;
    o.mode = "managed";
    o.relayUrls = "https://r.example.com";
    if (expect_code("managed no token", AnyLibStartWithOptions(&o), 5)) return 1;

    char* tok = strdup("secret-tok");
    if (!tok) return 2;
    o.controlToken = tok;
    o.requireTokens = 1;
    AnyLibStartResult r = AnyLibStartWithOptions(&o);
    if (expect_code("managed ok", r, 0)) return 1;
    if (r.address[0] == '\0' || r.listenerGeneration != 1) {
        fprintf(stderr, "managed ok: unexpected addr=%q gen=%lld\n", r.address, (long long)r.listenerGeneration);
        AnyLibStop();
        return 1;
    }

    memset(tok, 'x', strlen(tok));
    free(tok);
    o.controlToken = "secret-tok";
    if (expect_code("second start", AnyLibStartWithOptions(&o), 1)) {
        AnyLibStop();
        return 1;
    }
    AnyLibStop();
    return 0;
}
`
	require.NoError(t, os.WriteFile(callerSrc, []byte(cCode), 0o600))

	callerBin := filepath.Join(tmp, "caller")
	ccArgs := append(strings.Fields(cc)[1:], callerSrc, libPath, "-I", tmp, "-o", callerBin, "-pthread")
	if runtime.GOOS == "linux" {
		ccArgs = append(ccArgs, "-lm", "-ldl")
	} else if runtime.GOOS == "darwin" {
		ccArgs = append(ccArgs, "-framework", "CoreFoundation", "-framework", "Security")
	}
	ccCmd := exec.Command(strings.Fields(cc)[0], ccArgs...)
	ccOut, err = ccCmd.CombinedOutput()
	require.NoError(t, err, "compile C caller failed:\n%s", ccOut)

	runCmd := exec.Command(callerBin, t.TempDir(), nodeconfFixture(t))
	runOut, err := runCmd.CombinedOutput()
	require.NoError(t, err, "C caller failed:\n%s", runOut)
}
