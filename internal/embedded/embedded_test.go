package embedded

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/config"
	"github.com/anyproto/any/internal/server"
)

// nodeconfFixture is the in-repo sanitized placeholder
// (internal/config/nodeconf-placeholder.yml). It boots + binds but joins
// no network — exactly what these lifecycle tests need. Passed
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

const loopbackEphemeral = "127.0.0.1:0" // OS-assigned free port

// start is the lifecycle tests' shorthand for the common Options shape:
// ephemeral loopback listen, no push node.
func start(dataDir, nodeconfYAML string) (string, error) {
	return Start(Options{
		DataDir:      dataDir,
		ListenAddr:   loopbackEphemeral,
		NodeconfYAML: nodeconfYAML,
	})
}

// resetState clears any leftover singleton/drain state so a failed test
// can't poison the next one (the package state is process-global).
func resetState(t *testing.T) {
	t.Helper()
	// Best-effort graceful stop, then wait out any pending hard-stop drain.
	Stop(true)
	handleMu.Lock()
	prev := stopping
	handleMu.Unlock()
	if prev != nil {
		select {
		case <-prev:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for prior hard-stop drain")
		}
	}
	handleMu.Lock()
	stateSeq = 0
	desiredState = DeviceForeground
	handleMu.Unlock()
}

func TestStartAddressStop(t *testing.T) {
	resetState(t)
	defer resetState(t)

	addr, err := start(t.TempDir(), nodeconfFixture(t))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if addr == "" {
		t.Fatal("Start returned empty addr")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("returned addr %q not parseable: %v", addr, err)
	}
	if host == "" || port == "" || port == "0" {
		t.Fatalf("returned addr %q did not resolve to a bound host:port", addr)
	}
	if got := Address(); got != addr {
		t.Fatalf("Address() = %q, want %q (the bound addr from Start)", got, addr)
	}

	Stop(true)
	if got := Address(); got != "" {
		t.Fatalf("Address() = %q after Stop, want empty", got)
	}
}

func TestDoubleStartIsAlreadyRunning(t *testing.T) {
	resetState(t)
	defer resetState(t)

	if _, err := start(t.TempDir(), nodeconfFixture(t)); err != nil {
		t.Fatalf("first Start: %v", err)
	}
	_, err := start(t.TempDir(), nodeconfFixture(t))
	if !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("second Start err = %v, want ErrAlreadyRunning", err)
	}
}

func TestBadDataDirIsBadDirError(t *testing.T) {
	resetState(t)
	defer resetState(t)

	// Empty data dir is the simplest bad-dir case.
	if _, err := start("", nodeconfFixture(t)); !errors.Is(err, ErrBadDataDir) {
		t.Fatalf("empty data dir err = %v, want ErrBadDataDir", err)
	}

	// An un-creatable path (a child of a regular file) is also bad-dir.
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("setup file: %v", err)
	}
	badPath := filepath.Join(file, "child")
	if _, err := start(badPath, nodeconfFixture(t)); !errors.Is(err, ErrBadDataDir) {
		t.Fatalf("uncreatable data dir err = %v, want ErrBadDataDir", err)
	}
}

// An empty nodeconfYAML means "use the embedded default", so the host
// (an Android/iOS app) doesn't have to vendor its own copy of the
// production conf. Asserted on the assembled config rather than by
// starting: booting the default would join the production network.
func TestEmptyNodeconfFallsThroughToEmbeddedDefault(t *testing.T) {
	for _, in := range []string{"", "  \n\t "} {
		cfg := assembleConfig(Options{DataDir: t.TempDir(), ListenAddr: loopbackEphemeral, NodeconfYAML: in})
		if cfg.Network.Nodeconf != "" {
			t.Fatalf("nodeconf %q assembled to %q, want empty so LoadNodeconf picks the default", in, cfg.Network.Nodeconf)
		}
		raw, err := config.LoadNodeconf(cfg.Network)
		if err != nil {
			t.Fatalf("LoadNodeconf: %v", err)
		}
		if !strings.Contains(string(raw), "fileV2") {
			t.Error("fallback is not the production nodeconf")
		}
	}
}

// A supplied conf still wins over the default.
func TestSuppliedNodeconfWins(t *testing.T) {
	cfg := assembleConfig(Options{DataDir: t.TempDir(), ListenAddr: loopbackEphemeral, NodeconfYAML: nodeconfFixture(t)})
	raw, err := config.LoadNodeconf(cfg.Network)
	if err != nil {
		t.Fatalf("LoadNodeconf: %v", err)
	}
	if strings.Contains(string(raw), "fileV2") {
		t.Error("supplied placeholder was overridden by the production default")
	}
}

// TestStartStopRestartNoLeak exercises the start->stop->restart cycle N
// times on the SAME data dir (the background->foreground restart shape).
// With -race it proves the drain channel serializes teardown so two
// engines never run on one data dir, and the goroutine-count check guards
// against a leaked run goroutine / listener.
func TestStartStopRestartNoLeak(t *testing.T) {
	resetState(t)
	defer resetState(t)

	dataDir := t.TempDir()
	nodeconf := nodeconfFixture(t)

	// Let any pre-test goroutines settle, then snapshot the baseline.
	time.Sleep(200 * time.Millisecond)
	baseline := runtime.NumGoroutine()

	const cycles = 3
	for i := 0; i < cycles; i++ {
		addr, err := start(dataDir, nodeconf)
		if err != nil {
			t.Fatalf("cycle %d Start: %v", i, err)
		}
		if addr == "" {
			t.Fatalf("cycle %d Start returned empty addr", i)
		}
		// Alternate graceful and hard stops to cover both teardown paths
		// and the drain-channel wait on the next Start.
		Stop(i%2 == 0)
	}

	// Final graceful stop + drain wait so the last cycle is fully torn
	// down before we count goroutines.
	resetState(t)

	// Allow the runtime a moment to reap finished goroutines, then assert
	// we did not accumulate per-cycle leaks. A small constant slack
	// absorbs runtime/GC bookkeeping goroutines.
	var leaked int
	for attempt := 0; attempt < 20; attempt++ {
		time.Sleep(100 * time.Millisecond)
		leaked = runtime.NumGoroutine() - baseline
		if leaked <= 2 {
			leaked = 0
			break
		}
	}
	if leaked != 0 {
		t.Fatalf("goroutine leak across %d cycles: baseline=%d, leaked≈%d", cycles, baseline, leaked)
	}
}

// TestMemoryLimitApplied confirms Start installs the GOMEMLIMIT soft cap.
// debug.SetMemoryLimit(-1) returns the current limit without changing it.
func TestMemoryLimitApplied(t *testing.T) {
	resetState(t)
	defer resetState(t)

	// Set a sentinel limit first so we can observe Start overwrite it.
	// debug.SetMemoryLimit returns the PREVIOUS limit, and a -1 argument
	// reads the current one without changing it (used below to assert).
	prev := debug.SetMemoryLimit(1 << 62)
	t.Cleanup(func() { debug.SetMemoryLimit(prev) })

	addr, err := start(t.TempDir(), nodeconfFixture(t))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if addr == "" {
		t.Fatal("Start returned empty addr")
	}
	defer Stop(true)

	if got := debug.SetMemoryLimit(-1); got != gomemlimitBytes {
		t.Fatalf("GOMEMLIMIT = %d after Start, want %d (2 GiB)", got, gomemlimitBytes)
	}
}

// TestStopAndTrimReturnMemory confirms a graceful Stop returns a booted
// engine's heap to the OS before it returns, a hard stop once its
// teardown ends, and Trim at once, running or not.
func TestStopAndTrimReturnMemory(t *testing.T) {
	resetState(t)
	defer resetState(t)

	var calls atomic.Int32
	orig := freeOSMemory
	freeOSMemory = func() { calls.Add(1) }
	t.Cleanup(func() { freeOSMemory = orig })
	want := func(n int32, after string) {
		t.Helper()
		if got := calls.Load(); got != n {
			t.Fatalf("freed %d times after %s, want %d", got, after, n)
		}
	}

	addr, err := start(t.TempDir(), nodeconfFixture(t))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	Trim()
	want(1, "Trim while running")
	bootAccount(t, addr)
	want(1, "an account boot")
	Stop(true)
	want(2, "a graceful Stop")

	addr, err = start(t.TempDir(), nodeconfFixture(t))
	if err != nil {
		t.Fatalf("second Start: %v", err)
	}
	bootAccount(t, addr)
	handleMu.Lock()
	done := handle.done
	handleMu.Unlock()
	StopNow()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("hard stop teardown did not end")
	}
	want(3, "a hard stop")

	Trim()
	want(4, "Trim while stopped")
}

// bootAccount creates an account on the server at addr, which boots its
// engine.
func bootAccount(t *testing.T, addr string) {
	t.Helper()
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Post("http://"+addr+"/v1/auth", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("POST /v1/auth: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST /v1/auth: %d %s", resp.StatusCode, body)
	}
}

// TestAssembleConfigMode pins the ownership-mode bridge: "" and
// "standalone" both land on standalone, "managed" lands on managed, an
// unknown mode or a managed boot without a control token is refused
// as ErrBadOptions before any filesystem work.
func TestAssembleConfigMode(t *testing.T) {
	base := Options{DataDir: "/d", ListenAddr: loopbackEphemeral, NodeconfYAML: "networkId: test"}

	for _, in := range []string{"", "standalone"} {
		opts := base
		opts.Mode = in
		if err := validateOptions(opts); err != nil {
			t.Fatalf("Mode %q: validate err %v", in, err)
		}
		if cfg := assembleConfig(opts); cfg.Managed() || cfg.Mode != config.ModeStandalone {
			t.Fatalf("Mode %q assembled as %q, want standalone", in, cfg.Mode)
		}
	}

	opts := base
	opts.Mode = "managed"
	if err := validateOptions(opts); !errors.Is(err, ErrBadOptions) {
		t.Fatalf("managed without ControlToken: err %v, want ErrBadOptions", err)
	}
	opts.ControlToken = "tok"
	if err := validateOptions(opts); err != nil {
		t.Fatalf("managed with ControlToken: validate err %v", err)
	}
	if cfg := assembleConfig(opts); !cfg.Managed() {
		t.Fatalf("managed assembled as %q", cfg.Mode)
	}

	opts.Mode = "hosted"
	if err := validateOptions(opts); !errors.Is(err, ErrBadOptions) {
		t.Fatalf("unknown mode: err %v, want ErrBadOptions", err)
	}
}

// A host conf naming no network is the host's input error, refused
// before boot; an empty conf selects the embedded default.
func TestValidateOptionsNodeconf(t *testing.T) {
	for in, wantErr := range map[string]bool{
		"":                false,
		"  ":              false,
		"networkId: test": false,
		"nodes: []":       true,
		"networkId: [":    true,
	} {
		opts := Options{DataDir: "/d", ListenAddr: loopbackEphemeral, NodeconfYAML: in}
		err := validateOptions(opts)
		if wantErr != errors.Is(err, ErrBadOptions) {
			t.Errorf("NodeconfYAML %q: err %v, want ErrBadOptions=%v", in, err, wantErr)
		}
	}
}

// TestAssembleConfigPush pins the SYN-83 push-node bridge: Options
// push inputs land on cfg.Push and the config tristate alone decides
// activation — both fields non-empty ⇒ Active, anything less ⇒ off.
// Asserted on assembleConfig directly (no engine boot needed).
func TestAssembleConfigPush(t *testing.T) {
	base := Options{DataDir: "/d", ListenAddr: loopbackEphemeral, NodeconfYAML: "nc"}

	t.Run("no push inputs stays off", func(t *testing.T) {
		cfg := assembleConfig(base)
		if cfg.Push.Active() {
			t.Fatal("Push.Active() = true with no push inputs, want false")
		}
		if cfg.Push.PeerId != "" || len(cfg.Push.Addrs) != 0 {
			t.Fatalf("Push = %+v, want zero", cfg.Push)
		}
	})

	t.Run("peer id + addrs activates", func(t *testing.T) {
		opts := base
		opts.PushPeerId = "12D3KooWTestPushNode"
		opts.PushAddrs = "quic://host:1101, host2:1102 ,,"
		cfg := assembleConfig(opts)
		if !cfg.Push.Active() {
			t.Fatal("Push.Active() = false, want true (peer id + addrs set)")
		}
		if cfg.Push.PeerId != opts.PushPeerId {
			t.Fatalf("Push.PeerId = %q, want %q", cfg.Push.PeerId, opts.PushPeerId)
		}
		// Comma-split with trim, empties dropped — ANY_PUSH_ADDRS semantics.
		want := []string{"quic://host:1101", "host2:1102"}
		if len(cfg.Push.Addrs) != len(want) || cfg.Push.Addrs[0] != want[0] || cfg.Push.Addrs[1] != want[1] {
			t.Fatalf("Push.Addrs = %v, want %v", cfg.Push.Addrs, want)
		}
	})

	t.Run("peer id without addrs stays off", func(t *testing.T) {
		opts := base
		opts.PushPeerId = "12D3KooWTestPushNode"
		if cfg := assembleConfig(opts); cfg.Push.Active() {
			t.Fatal("Push.Active() = true without addrs, want false")
		}
	})

	t.Run("addrs without peer id stays off", func(t *testing.T) {
		opts := base
		opts.PushAddrs = "quic://host:1101"
		if cfg := assembleConfig(opts); cfg.Push.Active() {
			t.Fatal("Push.Active() = true without peer id, want false")
		}
	})
}

// TestDumpGoroutines confirms the dump replaces an earlier file with
// every goroutine's stack, the caller's included, leaves no temp file,
// and that an unwritable path is an error.
func TestDumpGoroutines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "goroutines.txt")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := DumpGoroutines(path); err != nil {
		t.Fatalf("DumpGoroutines: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "TestDumpGoroutines") {
		t.Fatalf("dump lacks the calling goroutine:\n%.500s", raw)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("dir holds %d entries after the dump, want only the dump", len(entries))
	}
	if err := DumpGoroutines(filepath.Join(t.TempDir(), "missing", "g.txt")); err == nil {
		t.Fatal("DumpGoroutines into a missing dir: want an error")
	}
}

// TestStartWaitsForGracefulStop confirms a Start on another thread waits
// for a graceful Stop's teardown instead of booting a second engine.
func TestStartWaitsForGracefulStop(t *testing.T) {
	resetState(t)
	defer resetState(t)

	done := make(chan struct{})
	handleMu.Lock()
	handle = &serverHandle{cancel: func() {}, done: done}
	handleMu.Unlock()
	stopped := make(chan struct{})
	go func() { Stop(true); close(stopped) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		handleMu.Lock()
		taken := handle == nil && stopping != nil
		handleMu.Unlock()
		if taken {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Stop did not take the handle")
		}
		time.Sleep(10 * time.Millisecond)
	}

	started := make(chan error, 1)
	go func() {
		_, err := start(t.TempDir(), nodeconfFixture(t))
		started <- err
	}()
	select {
	case err := <-started:
		t.Fatalf("Start returned during the graceful drain: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(done)
	<-stopped
	if err := <-started; err != nil {
		t.Fatalf("Start after the drain: %v", err)
	}
}

// TestSelfShutdownClearsHandle confirms that when RunWith exits on its own
// (such as POST /v1/shutdown), the handle clears before done closes so
// Address reports empty and a fresh Start succeeds.
func TestSelfShutdownClearsHandle(t *testing.T) {
	resetState(t)
	defer resetState(t)

	addr, err := Start(Options{
		DataDir:      t.TempDir(),
		ListenAddr:   loopbackEphemeral,
		NodeconfYAML: nodeconfFixture(t),
		Mode:         "managed",
		ControlToken: "tok",
	})
	require.NoError(t, err)

	handleMu.Lock()
	require.NotNil(t, handle)
	done := handle.done
	handleMu.Unlock()

	req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/v1/shutdown", nil)
	require.NoError(t, err)
	req.Header.Set("X-Any-Control-Token", "tok")
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("RunWith did not exit after POST /v1/shutdown")
	}

	assert.Empty(t, Address())

	nextAddr, err := start(t.TempDir(), nodeconfFixture(t))
	require.NoError(t, err)
	assert.NotEmpty(t, nextAddr)
	Stop(true)
}

// TestRequireTokens: the option reaches the running server, and off is the
// default.
func TestRequireTokens(t *testing.T) {
	require.False(t, assembleConfig(Options{}).Auth.RequireTokens)
	resetState(t)
	defer resetState(t)
	root := t.TempDir()
	addr, err := Start(Options{DataDir: root, ListenAddr: loopbackEphemeral, NodeconfYAML: nodeconfFixture(t), RequireTokens: true})
	require.NoError(t, err)
	own := server.ReadServerToken(root, addr)
	for token, want := range map[string]int{"": http.StatusUnauthorized, own: http.StatusOK} {
		req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/v1/auth", nil)
		require.NoError(t, err)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		// An unread reply can hold the server's stop for 5 s.
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		assert.Equal(t, want, resp.StatusCode, "with a token: %t", token != "")
	}
}

func TestRelayUrlsEnablesPairingCapabilityAndRejectsInvalid(t *testing.T) {
	resetState(t)
	defer resetState(t)

	for _, tc := range []struct {
		raw     string
		wantSub string
	}{
		{raw: "http://plaintext-relay.example.com", wantSub: "must use https://"},
		{raw: "relay.example:443", wantSub: "must use https://"},
		{raw: "localhost:3340", wantSub: "must use https://"},
		{raw: "https:relay.example", wantSub: "valid https:// relay URL"},
		{raw: "https://user:S3cr3tPW@relay.example", wantSub: "credentials, query, or fragment"},
		{raw: "https://user:S3cr3tPW/x@relay.example", wantSub: "valid https:// relay URL"},
		{raw: "https://user:S3cr3tPWexceeds/x@relay.example", wantSub: "valid https:// relay URL"},
		{raw: "https://relay.example/%zz missing host", wantSub: "valid https:// relay URL"},
		{raw: "https://relay.example?token=S3cr3tPW", wantSub: "credentials, query, or fragment"},
		{raw: "https://relay.example,https://user:S3cr3tPW@relay-2.example", wantSub: "credentials, query, or fragment"},
		{raw: "https://r\u00e9lay.example", wantSub: "ASCII host"},
		{raw: "https://[fe80::1%25eth0]", wantSub: "ASCII host"},
		{raw: "https://relay.example/" + strings.Repeat("a", 255), wantSub: "exceeds 255 bytes"},
		{raw: "https://relay.example/a\u200bb", wantSub: "control or invisible"},
	} {
		_, err := Start(Options{
			DataDir:      t.TempDir(),
			ListenAddr:   loopbackEphemeral,
			NodeconfYAML: nodeconfFixture(t),
			RelayUrls:    tc.raw,
		})
		require.ErrorIs(t, err, ErrBadOptions, tc.raw)
		assert.Equal(t, CodeBadOptions, Code(err), tc.raw)
		assert.Contains(t, err.Error(), tc.wantSub, tc.raw)
		assert.NotContains(t, err.Error(), "S3cr3tPW", tc.raw)
		assert.Empty(t, Address())
	}

	off := false
	addr, err := Start(Options{
		DataDir:          t.TempDir(),
		ListenAddr:       loopbackEphemeral,
		NodeconfYAML:     nodeconfFixture(t),
		RelayUrls:        "https://relay.example.com",
		GlobalP2PEnabled: &off,
	})
	require.NoError(t, err)
	defer Stop(true)

	resp, err := http.Get("http://" + addr + "/v1/auth")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var status api.AuthStatusResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&status))
	assert.True(t, status.Capabilities.Pair)
}
