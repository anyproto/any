package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	anysyncsdk "github.com/anyproto/any-sync-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/config"
)

type deviceStateCall struct {
	sdk         *anysyncsdk.SDK
	state       anysyncsdk.DeviceState
	socketsLost bool
}

type deviceStateRecorder struct {
	calls []deviceStateCall
	mu    sync.Mutex
}

func (r *deviceStateRecorder) record(sdk *anysyncsdk.SDK, state anysyncsdk.DeviceState, socketsLost bool) {
	r.mu.Lock()
	r.calls = append(r.calls, deviceStateCall{sdk: sdk, state: state, socketsLost: socketsLost})
	r.mu.Unlock()
}

func (r *deviceStateRecorder) snapshot() []deviceStateCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func (r *deviceStateRecorder) reset() {
	r.mu.Lock()
	r.calls = r.calls[:0]
	r.mu.Unlock()
}

type delayedAcceptListener struct {
	net.Listener
	delay time.Duration
}

func (l *delayedAcceptListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	time.Sleep(l.delay)
	return conn, nil
}

type stuckListener struct{ addr net.Addr }

func (s stuckListener) Accept() (net.Conn, error) { select {} }
func (s stuckListener) Close() error              { return nil }
func (s stuckListener) Addr() net.Addr            { return s.addr }

type killableListener struct {
	inner   net.Listener
	addr    net.Addr
	killed  chan struct{}
	closed  chan struct{}
	mu      sync.Mutex
	closeOp sync.Once
	park    bool
}

func (l *killableListener) killParked() {
	l.mu.Lock()
	if l.park {
		l.mu.Unlock()
		return
	}
	l.park = true
	inner := l.inner
	close(l.killed)
	l.mu.Unlock()
	if inner != nil {
		_ = inner.Close()
	}
}

func (l *killableListener) Accept() (net.Conn, error) {
	conn, err := l.inner.Accept()
	if err == nil {
		return conn, nil
	}
	select {
	case <-l.killed:
		<-l.closed
		return nil, net.ErrClosed
	default:
		return nil, err
	}
}

func (l *killableListener) Close() error {
	l.closeOp.Do(func() { close(l.closed) })
	return l.inner.Close()
}

func (l *killableListener) Addr() net.Addr { return l.addr }

func newKillableListener(inner net.Listener) *killableListener {
	return &killableListener{
		inner:  inner,
		addr:   inner.Addr(),
		killed: make(chan struct{}),
		closed: make(chan struct{}),
	}
}

type testSSEStream struct {
	resp  *http.Response
	lines chan string
}

func (s *testSSEStream) want(t *testing.T, sub string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case line, ok := <-s.lines:
			require.True(t, ok, "stream closed waiting for %q", sub)
			if strings.Contains(line, sub) {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %q on SSE stream", sub)
		}
	}
}

func openTestEventStream(t *testing.T, addr string) *testSSEStream {
	t.Helper()
	resp, err := (&http.Client{Transport: &http.Transport{}}).Get("http://" + addr + "/v1/events/subscribe?scope=device")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	s := &testSSEStream{resp: resp, lines: make(chan string, 256)}
	go func() {
		defer close(s.lines)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			s.lines <- sc.Text()
		}
	}()
	t.Cleanup(func() { _ = resp.Body.Close() })
	s.want(t, "event: ready")
	return s
}

type controlledServer struct {
	ctl    *Control
	runErr <-chan error
	dir    string
	addr   string
}

func startControlledServer(t *testing.T, opts RunOptions, mode, controlToken string) controlledServer {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Defaults()
	cfg.DataDir = dir
	cfg.Listen.Addr = "127.0.0.1:0"
	cfg.Network.Nodeconf = string(config.NodeconfPlaceholder())
	cfg.Index.Embedder = "none"
	cfg.WebUI.Enabled = false
	cfg.Mode = mode

	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan string, 1)
	ctlCh := make(chan *Control, 1)
	errCh := make(chan error, 1)

	opts.ControlToken = controlToken
	opts.Control = func(c *Control) { ctlCh <- c }
	opts.Ready = func(a string) { ready <- a }

	go func() {
		errCh <- RunWith(ctx, cfg, opts)
	}()

	var addr string
	select {
	case addr = <-ready:
	case err := <-errCh:
		t.Fatalf("RunWith exited before Ready: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for server Ready")
	}

	ctl := <-ctlCh
	t.Cleanup(func() {
		cancel()
		select {
		case <-errCh:
		case <-time.After(15 * time.Second):
			t.Error("RunWith did not stop on cleanup")
		}
	})
	return controlledServer{dir: dir, addr: addr, ctl: ctl, runErr: errCh}
}

func testFreshClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true},
		Timeout:   10 * time.Second,
	}
}

func testPublishDeviceEvent(t *testing.T, addr, typ string) {
	t.Helper()
	body := `{"scope":"device","type":"` + typ + `","data":{}}`
	resp, err := testFreshClient().Post("http://"+addr+"/v1/events", "application/json", strings.NewReader(body))
	require.NoError(t, err)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	require.Less(t, resp.StatusCode, 300, "%s", raw)
}

func testCheckHealth(addr string) error {
	resp, err := testFreshClient().Get("http://" + addr + "/v1/health")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}
	return nil
}

func bootTestAccountHTTP(t *testing.T, addr, controlToken, body string) api.AuthResponse {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/v1/auth", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if controlToken != "" {
		req.Header.Set(api.ControlTokenHeader, controlToken)
	}
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, "POST /v1/auth: %s", raw)
	var out api.AuthResponse
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

func readServerAddrFile(t *testing.T, dir string) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "*", "server.addr"))
	require.NoError(t, err)
	require.Len(t, matches, 1)
	raw, err := os.ReadFile(matches[0])
	require.NoError(t, err)
	return strings.TrimSpace(string(raw))
}

func TestRelistener_CheckHealthyUnderLoad(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	rl := newRelistener(ln, nil)
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "ok")
		}),
	}
	go func() { _ = srv.Serve(rl) }()
	t.Cleanup(func() { _ = srv.Close() })

	addr := rl.Addr().String()
	var okCount, failCount atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 16 {
		disableKeepAlives := i%2 == 0
		wg.Go(func() {
			tr := &http.Transport{DisableKeepAlives: disableKeepAlives}
			defer tr.CloseIdleConnections()
			cl := &http.Client{
				Transport: tr,
				Timeout:   5 * time.Second,
			}
			for {
				select {
				case <-stop:
					return
				default:
				}
				resp, err := cl.Get("http://" + addr)
				if err != nil {
					failCount.Add(1)
				} else {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					okCount.Add(1)
				}
				if disableKeepAlives {
					// Pace fresh TCP dials so repeated or parallel runs stay well below the ephemeral port ceiling.
					time.Sleep(2 * time.Millisecond)
				}
			}
		})
	}

	falseDead := 0
	for range 300 {
		alive, err := rl.checkAlive(checkDialTimeout, checkAcceptMinWait)
		require.NoError(t, err)
		if !alive {
			falseDead++
		}
		time.Sleep(2 * time.Millisecond)
	}
	close(stop)
	wg.Wait()

	assert.Zero(t, falseDead, "healthy listener reported dead")
	assert.Zero(t, failCount.Load(), "HTTP requests failed during alive checks")
	assert.Greater(t, okCount.Load(), int64(0))
	assert.Equal(t, int64(1), rl.Generation())
}

func TestRelistener_CheckAliveSlowWakeMinAcceptWait(t *testing.T) {
	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	rl := newRelistener(&delayedAcceptListener{Listener: rawLn, delay: 25 * time.Millisecond}, nil)
	srv := &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
	go func() { _ = srv.Serve(rl) }()
	t.Cleanup(func() { _ = srv.Close() })

	// dialTimeout (10ms) is shorter than the 25ms accept delay; minAcceptWait
	// (80ms) guarantees the accept wait gets its own budget.
	alive, err := rl.checkAlive(10*time.Millisecond, 80*time.Millisecond)
	require.NoError(t, err)
	assert.True(t, alive)
}

func TestRelistener_CheckAliveLateAccept400ms(t *testing.T) {
	srv := startControlledServer(t, RunOptions{
		Listen: func(network, address string) (net.Listener, error) {
			raw, err := net.Listen(network, address)
			if err != nil {
				return nil, err
			}
			return &delayedAcceptListener{Listener: raw, delay: 400 * time.Millisecond}, nil
		},
	}, "", "")
	var rec deviceStateRecorder
	srv.ctl.d.onDeviceState = rec.record
	bootTestAccountHTTP(t, srv.addr, "", `{}`)

	gotAddr, gen, err := srv.ctl.SetDeviceState(anysyncsdk.DeviceForeground, 0)
	require.NoError(t, err)
	assert.Equal(t, srv.addr, gotAddr)
	assert.Equal(t, int64(1), gen, "healthy listener with 400ms late Accept must not be replaced")
	calls := rec.snapshot()
	require.Len(t, calls, 1)
	assert.False(t, calls[0].socketsLost)
}

func TestRelistener_CheckAliveUnderCPUContention(t *testing.T) {
	srv := startControlledServer(t, RunOptions{}, "", "")
	// Ensure e.Start("") is parked in Accept before saturating all Ps.
	require.NoError(t, testCheckHealth(srv.addr))

	var stop atomic.Bool
	var wg sync.WaitGroup
	spinners := max(8, 4*runtime.GOMAXPROCS(0))
	for range spinners {
		wg.Go(func() {
			x := 1
			for !stop.Load() {
				for range 200000 {
					x = x*31 + 7
				}
			}
			runtime.KeepAlive(x)
		})
	}
	t.Cleanup(func() {
		stop.Store(true)
		wg.Wait()
	})

	falseDead := 0
	for range 15 {
		alive, err := srv.ctl.ln.checkAlive(checkDialTimeout, checkAcceptMinWait)
		require.NoError(t, err)
		if !alive {
			falseDead++
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop.Store(true)
	wg.Wait()
	assert.Zero(t, falseDead, "healthy listener falsely reported dead under CPU contention")
}

func TestRelistener_CheckPortTakenByForeignListener(t *testing.T) {
	var mu sync.Mutex
	var first *killableListener
	listen := func(network, address string) (net.Listener, error) {
		raw, err := net.Listen(network, address)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		if first == nil {
			first = newKillableListener(raw)
			return first, nil
		}
		return raw, nil
	}

	srv := startControlledServer(t, RunOptions{Listen: listen}, "", "")
	dir, ctl, addr := srv.dir, srv.ctl, srv.addr
	bootTestAccountHTTP(t, addr, "", `{}`)
	require.Equal(t, addr, readServerAddrFile(t, dir))
	stream := openTestEventStream(t, addr)
	testPublishDeviceEvent(t, addr, "before.thief")
	stream.want(t, "before.thief")

	// Kill the original socket while keeping Accept parked, then occupy its port.
	first.killParked()
	thief, err := net.Listen("tcp", addr)
	require.NoError(t, err)
	t.Cleanup(func() { _ = thief.Close() })
	go func() {
		for {
			c, err := thief.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	// Plain dial succeeds against the foreign listener, but checkAlive rejects it.
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	require.NoError(t, err)
	_ = conn.Close()
	alive, err := ctl.ln.checkAlive(100*time.Millisecond, checkAcceptMinWait)
	require.NoError(t, err)
	require.False(t, alive)

	nextAddr, gen, err := ctl.SetDeviceState(anysyncsdk.DeviceForeground, 0)
	require.NoError(t, err)
	assert.NotEqual(t, addr, nextAddr)
	assert.Equal(t, int64(2), gen)
	assert.Equal(t, nextAddr, ctl.Addr())
	assert.Equal(t, nextAddr, readServerAddrFile(t, dir))
	require.NoError(t, testCheckHealth(nextAddr))

	testPublishDeviceEvent(t, nextAddr, "after.thief")
	stream.want(t, "after.thief")
}

func TestRelistener_BindFailureKeepsEngineAndNextCallSucceeds(t *testing.T) {
	errBind := errors.New("injected bind failure")
	var failBind atomic.Bool
	var mu sync.Mutex
	var first *killableListener

	listen := func(network, address string) (net.Listener, error) {
		if failBind.Load() {
			return nil, errBind
		}
		raw, err := net.Listen(network, address)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		if first == nil {
			first = newKillableListener(raw)
			return first, nil
		}
		return raw, nil
	}

	srv := startControlledServer(t, RunOptions{Listen: listen}, "", "")
	dir, ctl, addr, runErr := srv.dir, srv.ctl, srv.addr, srv.runErr
	var rec deviceStateRecorder
	ctl.d.onDeviceState = rec.record
	bootTestAccountHTTP(t, addr, "", `{}`)
	stream := openTestEventStream(t, addr)
	testPublishDeviceEvent(t, addr, "before.fail")
	stream.want(t, "before.fail")

	first.killParked()
	failBind.Store(true)

	_, _, err := ctl.SetDeviceState(anysyncsdk.DeviceBackground, 0)
	require.ErrorIs(t, err, errBind)
	assert.Equal(t, int64(1), ctl.Generation())

	// Server stays alive and SDK still saw socketsLost=true.
	select {
	case err := <-runErr:
		t.Fatalf("RunWith exited after bind failure: %v", err)
	default:
	}
	calls := rec.snapshot()
	require.Len(t, calls, 1)
	assert.Equal(t, anysyncsdk.DeviceBackground, calls[0].state)
	assert.True(t, calls[0].socketsLost)

	// Next call binds cleanly and restores HTTP while keeping the live stream.
	failBind.Store(false)
	nextAddr, gen, err := ctl.SetDeviceState(anysyncsdk.DeviceForeground, 0)
	require.NoError(t, err)
	assert.Equal(t, addr, nextAddr)
	assert.Equal(t, int64(2), gen)
	assert.Equal(t, nextAddr, readServerAddrFile(t, dir))
	require.NoError(t, testCheckHealth(nextAddr))

	calls = rec.snapshot()
	require.Len(t, calls, 2)
	assert.Equal(t, anysyncsdk.DeviceForeground, calls[1].state)
	assert.True(t, calls[1].socketsLost)

	testPublishDeviceEvent(t, nextAddr, "after.recover")
	stream.want(t, "after.recover")
}

func TestRelistener_ForeignListenerStuckRejectsAlive(t *testing.T) {
	other, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer other.Close()
	go func() {
		for {
			c, err := other.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	rl := newRelistener(stuckListener{addr: other.Addr()}, nil)
	alive, err := rl.checkAlive(100*time.Millisecond, checkAcceptMinWait)
	require.NoError(t, err)
	assert.False(t, alive)
}

func TestDeviceState_AllFourEngineStatesAndReplayOrdering(t *testing.T) {
	t.Run("before boot and across account switch", func(t *testing.T) {
		srv := startControlledServer(t, RunOptions{}, config.ModeManaged, "tok")
		ctl, addr := srv.ctl, srv.addr
		var rec deviceStateRecorder
		ctl.d.onDeviceState = rec.record

		// 1. Before any engine is booted (unauthorized server).
		_, gen, err := ctl.SetDeviceState(anysyncsdk.DeviceBackground, 1)
		require.NoError(t, err)
		assert.Equal(t, int64(1), gen)
		assert.Empty(t, rec.snapshot())

		// Boot account 1: remembered background reaches SDK1 once (no duplicate on open).
		acct1 := bootTestAccountHTTP(t, addr, "tok", `{}`)
		require.NotEmpty(t, acct1.AccountId)
		calls := rec.snapshot()
		require.Len(t, calls, 1)
		sdk1 := calls[0].sdk
		require.NotNil(t, sdk1)
		assert.Equal(t, anysyncsdk.DeviceBackground, calls[0].state)
		assert.False(t, calls[0].socketsLost)

		// 4. Account switch (replace: true): remembered state reaches SDK2.
		tmpD, tmpE := offlineDeps(t)
		other := postAuth(t, tmpE, `{}`)
		tmpD.teardownEngine(engineLog, api.SubscribeClosedServerShutdown)
		require.NotEmpty(t, other.Mnemonic)
		switchBody, err := json.Marshal(map[string]any{"mnemonic": other.Mnemonic, "replace": true})
		require.NoError(t, err)
		acct2 := bootTestAccountHTTP(t, addr, "tok", string(switchBody))
		require.NotEmpty(t, acct2.AccountId)
		require.NotEqual(t, acct1.AccountId, acct2.AccountId)
		calls = rec.snapshot()
		require.Len(t, calls, 2)
		sdk2 := calls[1].sdk
		require.NotNil(t, sdk2)
		assert.NotSame(t, sdk1, sdk2)
		assert.Equal(t, anysyncsdk.DeviceBackground, calls[1].state)
		assert.False(t, calls[1].socketsLost)
	})

	t.Run("during boot via bootingSDK", func(t *testing.T) {
		d, cleanup := newTestDeps(t)
		defer cleanup()
		var rec deviceStateRecorder
		d.onDeviceState = rec.record

		d.ready.Store(false)
		d.bootingSDK.Store(d.sdk)

		d.setDeviceState(anysyncsdk.DeviceBackground, 1, false)
		calls := rec.snapshot()
		require.Len(t, calls, 1)
		assert.Same(t, d.sdk, calls[0].sdk)
		assert.Equal(t, anysyncsdk.DeviceBackground, calls[0].state)

		// Opening the engine after bootingSDK already received seq 1 must not replay.
		d.bootingSDK.Store(nil)
		d.ready.Store(true)
		d.applyDeviceState()
		assert.Len(t, rec.snapshot(), 1)
	})

	t.Run("while login waits for first sync", func(t *testing.T) {
		d, e := offlineDeps(t)
		var rec deviceStateRecorder
		d.onDeviceState = rec.record
		releaseSync := make(chan struct{})
		d.firstSync = func(ctx context.Context, _ *anysyncsdk.SDK) error {
			select {
			case <-releaseSync:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		// Create an account in another dir to obtain a valid BIP-39 mnemonic.
		tmpD, tmpE := offlineDeps(t)
		created := postAuth(t, tmpE, `{}`)
		tmpD.teardownEngine(engineLog, api.SubscribeClosedServerShutdown)
		require.NotEmpty(t, created.Mnemonic)

		body, err := json.Marshal(map[string]string{"mnemonic": created.Mnemonic})
		require.NoError(t, err)
		loginResp := postAuth(t, e, string(body))
		require.NotNil(t, loginResp.Login)
		t.Cleanup(func() {
			close(releaseSync)
			d.teardownEngine(engineLog, api.SubscribeClosedServerShutdown)
		})

		st := authStatusOf(t, e)
		require.False(t, st.Authorized)
		require.NotNil(t, st.Login)

		d.setDeviceState(anysyncsdk.DeviceBackground, 1, false)
		calls := rec.snapshot()
		require.Len(t, calls, 1)
		assert.Equal(t, anysyncsdk.DeviceBackground, calls[0].state)
		assert.False(t, calls[0].socketsLost)
		w := d.login.Load()
		require.NotNil(t, w)
		assert.Same(t, w.sdk, calls[0].sdk)
	})

	t.Run("replay never overwrites newer call", func(t *testing.T) {
		d, cleanup := newTestDeps(t)
		defer cleanup()
		var rec deviceStateRecorder
		d.onDeviceState = rec.record

		for i := range 50 {
			rec.reset()
			baseSeq := uint64(i*2 + 1)
			d.ready.Store(false)
			d.setDeviceState(anysyncsdk.DeviceBackground, baseSeq, false)
			d.ready.Store(true)

			var wg sync.WaitGroup
			wg.Go(func() { d.applyDeviceState() })
			wg.Go(func() { d.setDeviceState(anysyncsdk.DeviceForeground, baseSeq+1, false) })
			wg.Wait()

			calls := rec.snapshot()
			require.NotEmpty(t, calls)
			last := calls[len(calls)-1]
			assert.Equal(t, anysyncsdk.DeviceForeground, last.state, "iteration %d: stale replay overwrote newer call", i)
		}
	})

	t.Run("out-of-order seq preserves newer state and forwards socketsLost", func(t *testing.T) {
		d, cleanup := newTestDeps(t)
		defer cleanup()
		var rec deviceStateRecorder
		d.onDeviceState = rec.record

		d.setDeviceState(anysyncsdk.DeviceBackground, 5, false)
		// Stale foreground with healthy listener is ignored.
		d.setDeviceState(anysyncsdk.DeviceForeground, 4, false)
		calls := rec.snapshot()
		require.Len(t, calls, 1)
		assert.Equal(t, anysyncsdk.DeviceBackground, calls[0].state)
		assert.False(t, calls[0].socketsLost)

		// Stale foreground with socketsLost=true keeps Background while still flushing.
		d.setDeviceState(anysyncsdk.DeviceForeground, 3, true)
		calls = rec.snapshot()
		require.Len(t, calls, 2)
		assert.Equal(t, anysyncsdk.DeviceBackground, calls[1].state)
		assert.True(t, calls[1].socketsLost)
	})

	t.Run("mid-start Control catch-up delivers background and yields to newer seq", func(t *testing.T) {
		srv := startControlledServer(t, RunOptions{}, "", "")
		var rec deviceStateRecorder
		srv.ctl.d.onDeviceState = rec.record
		bootTestAccountHTTP(t, srv.addr, "", `{}`)

		// Catch-up call with seq=1 delivers DeviceBackground (not foreground).
		_, gen, err := srv.ctl.SetDeviceState(anysyncsdk.DeviceBackground, 1)
		require.NoError(t, err)
		assert.Equal(t, int64(1), gen)
		calls := rec.snapshot()
		require.Len(t, calls, 1)
		assert.Equal(t, anysyncsdk.DeviceBackground, calls[0].state)
		assert.False(t, calls[0].socketsLost)

		// A newer foreground call (seq=3) wins over a delayed catch-up (seq=2).
		_, _, err = srv.ctl.SetDeviceState(anysyncsdk.DeviceForeground, 3)
		require.NoError(t, err)
		_, _, err = srv.ctl.SetDeviceState(anysyncsdk.DeviceBackground, 2)
		require.NoError(t, err)
		calls = rec.snapshot()
		require.Len(t, calls, 2)
		assert.Equal(t, anysyncsdk.DeviceForeground, calls[1].state)
	})

	t.Run("InitialDeviceState reaches booted engine and seeds seq", func(t *testing.T) {
		var mu sync.Mutex
		var got []deviceStateCall
		opts := RunOptions{
			InitialDeviceState: &InitialDeviceState{State: anysyncsdk.DeviceBackground, Seq: 2},
			OnDeviceState: func(state anysyncsdk.DeviceState, socketsLost bool) {
				mu.Lock()
				got = append(got, deviceStateCall{state: state, socketsLost: socketsLost})
				mu.Unlock()
			},
		}
		srv := startControlledServer(t, opts, "", "")
		bootTestAccountHTTP(t, srv.addr, "", `{}`)

		mu.Lock()
		first := slices.Clone(got)
		mu.Unlock()
		require.Len(t, first, 1)
		assert.Equal(t, anysyncsdk.DeviceBackground, first[0].state)
		assert.False(t, first[0].socketsLost)

		// A seq older than InitialDeviceState.Seq (2) is ignored directly.
		_, _, err := srv.ctl.SetDeviceState(anysyncsdk.DeviceForeground, 1)
		require.NoError(t, err)
		mu.Lock()
		afterStale := slices.Clone(got)
		mu.Unlock()
		require.Len(t, afterStale, 1)

		// A newer seq overrides InitialDeviceState; a later lower seq is ignored.
		_, _, err = srv.ctl.SetDeviceState(anysyncsdk.DeviceForeground, 3)
		require.NoError(t, err)
		_, _, err = srv.ctl.SetDeviceState(anysyncsdk.DeviceBackground, 2)
		require.NoError(t, err)

		mu.Lock()
		final := slices.Clone(got)
		mu.Unlock()
		require.Len(t, final, 2)
		assert.Equal(t, anysyncsdk.DeviceForeground, final[1].state)
	})
}

func TestRelistener_RebindTransientAddrInUseAndCloseDuringRetry(t *testing.T) {
	t.Run("retries same port on EADDRINUSE and succeeds", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		origAddr := ln.Addr().String()
		var attempts atomic.Int32
		rl := newRelistener(ln, func(network, address string) (net.Listener, error) {
			if attempts.Add(1) == 1 {
				return nil, syscall.EADDRINUSE
			}
			return net.Listen(network, address)
		})
		defer rl.Close()

		gotAddr, gen, err := rl.Rebind()
		require.NoError(t, err)
		assert.Equal(t, origAddr, gotAddr.String())
		assert.Equal(t, int64(2), gen)
		assert.Equal(t, int32(2), attempts.Load())
	})

	t.Run("Close aborts retry backoff and failing bind with ErrClosed", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		rl := newRelistener(ln, func(string, string) (net.Listener, error) {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
			return nil, errors.New("bind denied")
		})

		errCh := make(chan error, 1)
		go func() {
			_, _, err := rl.Rebind()
			errCh <- err
		}()
		<-entered
		require.NoError(t, rl.Close())
		close(release)
		require.ErrorIs(t, <-errCh, net.ErrClosed)
	})
}
