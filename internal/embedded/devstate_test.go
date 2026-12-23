package embedded

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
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
)

type controllableListener struct {
	inner   net.Listener
	addr    net.Addr
	failErr error
	killed  chan struct{}
	closed  chan struct{}
	mode    int // 0 live, 1 parked, 2 failing
	mu      sync.Mutex
	closeOp sync.Once
}

func (l *controllableListener) killParked() {
	l.kill(1, nil)
}

func (l *controllableListener) killFailing(err error) {
	l.kill(2, err)
}

func (l *controllableListener) kill(mode int, err error) {
	l.mu.Lock()
	if l.mode != 0 {
		l.mu.Unlock()
		return
	}
	l.mode = mode
	l.failErr = err
	inner := l.inner
	close(l.killed)
	l.mu.Unlock()
	if inner != nil {
		_ = inner.Close()
	}
}

func (l *controllableListener) Accept() (net.Conn, error) {
	conn, err := l.inner.Accept()
	if err == nil {
		return conn, nil
	}
	select {
	case <-l.killed:
		l.mu.Lock()
		mode, ferr := l.mode, l.failErr
		l.mu.Unlock()
		if mode == 2 {
			return nil, ferr
		}
		<-l.closed
		return nil, net.ErrClosed
	default:
		return nil, err
	}
}

func (l *controllableListener) Close() error {
	l.closeOp.Do(func() { close(l.closed) })
	return l.inner.Close()
}

func (l *controllableListener) Addr() net.Addr { return l.addr }

func newControllableListener(inner net.Listener) *controllableListener {
	return &controllableListener{
		inner:  inner,
		addr:   inner.Addr(),
		killed: make(chan struct{}),
		closed: make(chan struct{}),
	}
}

type sseStream struct {
	resp  *http.Response
	lines chan string
}

func (s *sseStream) want(t *testing.T, sub string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case line, ok := <-s.lines:
			require.True(t, ok, "stream ended waiting for %q", sub)
			if strings.Contains(line, sub) {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %q", sub)
		}
	}
}

func openEventStream(t *testing.T, addr string) *sseStream {
	t.Helper()
	resp, err := (&http.Client{Transport: &http.Transport{}}).Get("http://" + addr + "/v1/events/subscribe?scope=device")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	return newSSEStream(t, resp)
}

func openSpacesStream(t *testing.T, addr string) *sseStream {
	t.Helper()
	resp, err := (&http.Client{Transport: &http.Transport{}}).Post(
		"http://"+addr+"/v1/spaces/query/subscribe",
		"application/json",
		strings.NewReader(`{}`),
	)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	return newSSEStream(t, resp)
}

func newSSEStream(t *testing.T, resp *http.Response) *sseStream {
	t.Helper()
	s := &sseStream{resp: resp, lines: make(chan string, 256)}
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

func freshHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true},
		Timeout:   10 * time.Second,
	}
}

func checkHealth(addr string) error {
	resp, err := freshHTTPClient().Get("http://" + addr + "/v1/health")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

func publishDeviceEvent(t *testing.T, addr, typ string) {
	t.Helper()
	resp, err := freshHTTPClient().Post(
		"http://"+addr+"/v1/events",
		"application/json",
		strings.NewReader(`{"scope":"device","type":"`+typ+`","data":{}}`),
	)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	require.Less(t, resp.StatusCode, 300, "%s", body)
}

func readAddrFile(t *testing.T, dir string) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "*", "server.addr"))
	require.NoError(t, err)
	require.Len(t, matches, 1)
	raw, err := os.ReadFile(matches[0])
	require.NoError(t, err)
	return strings.TrimSpace(string(raw))
}

func withListenHook(t *testing.T, fn func(network, addr string) (net.Listener, error)) {
	t.Helper()
	handleMu.Lock()
	prev := listenFn
	listenFn = fn
	handleMu.Unlock()
	t.Cleanup(func() {
		handleMu.Lock()
		listenFn = prev
		handleMu.Unlock()
	})
}

func withDeviceStateObserver(t *testing.T, fn func(state anysyncsdk.DeviceState, socketsLost bool)) {
	t.Helper()
	handleMu.Lock()
	prev := onDeviceStateFn
	onDeviceStateFn = fn
	handleMu.Unlock()
	t.Cleanup(func() {
		handleMu.Lock()
		onDeviceStateFn = prev
		handleMu.Unlock()
	})
}

func TestDeviceStateMapping(t *testing.T) {
	assert.Equal(t, DeviceState(0), DeviceBackground)
	assert.Equal(t, DeviceState(1), DeviceForeground)
	assert.Equal(t, anysyncsdk.DeviceState(0), anysyncsdk.DeviceForeground)
	assert.Equal(t, anysyncsdk.DeviceState(1), anysyncsdk.DeviceBackground)

	gotBg, err := toSDKDeviceState(DeviceBackground)
	require.NoError(t, err)
	assert.Equal(t, anysyncsdk.DeviceBackground, gotBg)

	gotFg, err := toSDKDeviceState(DeviceForeground)
	require.NoError(t, err)
	assert.Equal(t, anysyncsdk.DeviceForeground, gotFg)

	_, err = toSDKDeviceState(DeviceState(2))
	require.ErrorIs(t, err, ErrBadOptions)
	assert.Equal(t, CodeBadOptions, Code(err))
}

func TestSetDeviceState_HealthyListenerPreservesGeneration(t *testing.T) {
	resetState(t)
	defer resetState(t)

	res, err := StartWithResult(Options{
		DataDir:      t.TempDir(),
		ListenAddr:   loopbackEphemeral,
		NodeconfYAML: nodeconfFixture(t),
	})
	require.NoError(t, err)
	assert.Equal(t, int64(1), res.ListenerGeneration)
	assert.Equal(t, res.Address, Address())

	for _, state := range []DeviceState{DeviceBackground, DeviceForeground, DeviceBackground, DeviceForeground} {
		got, err := SetDeviceState(state)
		require.NoError(t, err)
		assert.Equal(t, res.Address, got.Address)
		assert.Equal(t, int64(1), got.ListenerGeneration)
	}
	require.NoError(t, checkHealth(res.Address))
}

func TestSetDeviceState_DeadParkedAndFailingListenersKeepStreams(t *testing.T) {
	resetState(t)
	defer resetState(t)

	var mu sync.Mutex
	var current *controllableListener
	withListenHook(t, func(network, addr string) (net.Listener, error) {
		raw, err := net.Listen(network, addr)
		if err != nil {
			return nil, err
		}
		cl := newControllableListener(raw)
		mu.Lock()
		current = cl
		mu.Unlock()
		return cl, nil
	})

	startRes, err := StartWithResult(Options{
		DataDir:      t.TempDir(),
		ListenAddr:   loopbackEphemeral,
		NodeconfYAML: nodeconfFixture(t),
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), startRes.ListenerGeneration)
	bootAccount(t, startRes.Address)

	evStream := openEventStream(t, startRes.Address)
	spStream := openSpacesStream(t, startRes.Address)
	spStream.want(t, "event: snapshot")
	publishDeviceEvent(t, startRes.Address, "dev.before")
	evStream.want(t, "dev.before")

	// Parked dead socket replaced by a background call (e.g. silent push).
	mu.Lock()
	first := current
	mu.Unlock()
	first.killParked()
	require.Error(t, checkHealth(startRes.Address))

	bgRes, err := SetDeviceState(DeviceBackground)
	require.NoError(t, err)
	assert.Equal(t, startRes.Address, bgRes.Address)
	assert.Equal(t, int64(2), bgRes.ListenerGeneration)
	require.NoError(t, checkHealth(bgRes.Address))
	publishDeviceEvent(t, bgRes.Address, "dev.after.parked")
	evStream.want(t, "dev.after.parked")

	// Failing Accept socket replaced by a foreground call.
	mu.Lock()
	second := current
	mu.Unlock()
	second.killFailing(syscall.EINVAL)
	require.Error(t, checkHealth(bgRes.Address))

	fgRes, err := SetDeviceState(DeviceForeground)
	require.NoError(t, err)
	assert.Equal(t, startRes.Address, fgRes.Address)
	assert.Equal(t, int64(3), fgRes.ListenerGeneration)
	require.NoError(t, checkHealth(fgRes.Address))
	publishDeviceEvent(t, fgRes.Address, "dev.after.failing")
	evStream.want(t, "dev.after.failing")
}

func TestSetDeviceState_PortTakenFallbackUpdatesAddrAndFile(t *testing.T) {
	resetState(t)
	defer resetState(t)

	var mu sync.Mutex
	var first *controllableListener
	withListenHook(t, func(network, addr string) (net.Listener, error) {
		raw, err := net.Listen(network, addr)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		if first == nil {
			first = newControllableListener(raw)
			return first, nil
		}
		return raw, nil
	})

	dir := t.TempDir()
	startRes, err := StartWithResult(Options{
		DataDir:      dir,
		ListenAddr:   loopbackEphemeral,
		NodeconfYAML: nodeconfFixture(t),
	})
	require.NoError(t, err)
	bootAccount(t, startRes.Address)
	require.Equal(t, startRes.Address, readAddrFile(t, dir))
	stream := openEventStream(t, startRes.Address)

	first.killParked()
	thief, err := net.Listen("tcp", startRes.Address)
	require.NoError(t, err)
	defer thief.Close()
	go func() {
		for {
			c, err := thief.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	res, err := SetDeviceState(DeviceForeground)
	require.NoError(t, err)
	assert.NotEqual(t, startRes.Address, res.Address)
	assert.Equal(t, int64(2), res.ListenerGeneration)
	assert.Equal(t, res.Address, Address())
	assert.Equal(t, res.Address, readAddrFile(t, dir))
	require.NoError(t, checkHealth(res.Address))
	publishDeviceEvent(t, res.Address, "dev.moved")
	stream.want(t, "dev.moved")
}

func TestSetDeviceState_BindFailureThenRecovery(t *testing.T) {
	resetState(t)
	defer resetState(t)

	errBind := errors.New("no sockets available")
	var failBind atomic.Bool
	var mu sync.Mutex
	var first *controllableListener
	withListenHook(t, func(network, addr string) (net.Listener, error) {
		if failBind.Load() {
			return nil, errBind
		}
		raw, err := net.Listen(network, addr)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		if first == nil {
			first = newControllableListener(raw)
			return first, nil
		}
		return raw, nil
	})

	startRes, err := StartWithResult(Options{
		DataDir:      t.TempDir(),
		ListenAddr:   loopbackEphemeral,
		NodeconfYAML: nodeconfFixture(t),
	})
	require.NoError(t, err)
	bootAccount(t, startRes.Address)
	stream := openEventStream(t, startRes.Address)

	first.killParked()
	failBind.Store(true)

	failRes, err := SetDeviceState(DeviceBackground)
	require.ErrorIs(t, err, ErrListen)
	assert.Equal(t, CodeListenFailed, Code(err))
	assert.Empty(t, failRes.Address)
	assert.Zero(t, failRes.ListenerGeneration)

	failBind.Store(false)
	okRes, err := SetDeviceState(DeviceForeground)
	require.NoError(t, err)
	assert.Equal(t, startRes.Address, okRes.Address)
	assert.Equal(t, int64(2), okRes.ListenerGeneration)
	require.NoError(t, checkHealth(okRes.Address))
	publishDeviceEvent(t, okRes.Address, "dev.recovered")
	stream.want(t, "dev.recovered")
}

func TestSetDeviceState_MidStartBackgroundChecksListener(t *testing.T) {
	resetState(t)
	defer resetState(t)

	var first atomic.Pointer[controllableListener]
	withListenHook(t, func(network, addr string) (net.Listener, error) {
		raw, err := net.Listen(network, addr)
		if err != nil {
			return nil, err
		}
		if first.Load() == nil {
			cl := newControllableListener(raw)
			first.Store(cl)
			// Simulate the host entering background and losing the socket
			// between bind and Start returning.
			cl.killParked()
			_, err := SetDeviceState(DeviceBackground)
			if !errors.Is(err, ErrNotRunning) {
				return nil, fmt.Errorf("expected ErrNotRunning during Start, got %v", err)
			}
			return cl, nil
		}
		return raw, nil
	})

	res, err := StartWithResult(Options{
		DataDir:      t.TempDir(),
		ListenAddr:   loopbackEphemeral,
		NodeconfYAML: nodeconfFixture(t),
	})
	require.NoError(t, err)
	assert.Equal(t, int64(2), res.ListenerGeneration)
	assert.Equal(t, res.Address, Address())
	require.NoError(t, checkHealth(res.Address))
}

func TestSetDeviceState_MidStartRebindFailureMapsToBootFailed(t *testing.T) {
	resetState(t)
	defer resetState(t)

	errBind := errors.New("no sockets available")
	t.Run("initial bind failure", func(t *testing.T) {
		resetState(t)
		withListenHook(t, func(string, string) (net.Listener, error) {
			return nil, errBind
		})
		res, err := StartWithResult(Options{
			DataDir:      t.TempDir(),
			ListenAddr:   loopbackEphemeral,
			NodeconfYAML: nodeconfFixture(t),
		})
		require.Error(t, err)
		assert.Equal(t, CodeBootFailed, Code(err))
		assert.NotErrorIs(t, err, ErrListen)
		assert.Empty(t, res.Address)
		assert.Zero(t, res.ListenerGeneration)
		assert.Empty(t, Address())
	})

	t.Run("mid-start rebind failure", func(t *testing.T) {
		resetState(t)
		var first atomic.Pointer[controllableListener]
		withListenHook(t, func(network, addr string) (net.Listener, error) {
			if first.Load() == nil {
				raw, err := net.Listen(network, addr)
				if err != nil {
					return nil, err
				}
				cl := newControllableListener(raw)
				first.Store(cl)
				cl.killParked()
				_, _ = SetDeviceState(DeviceBackground)
				return cl, nil
			}
			return nil, errBind
		})

		res, err := StartWithResult(Options{
			DataDir:      t.TempDir(),
			ListenAddr:   loopbackEphemeral,
			NodeconfYAML: nodeconfFixture(t),
		})
		require.Error(t, err)
		assert.Equal(t, CodeBootFailed, Code(err))
		assert.NotErrorIs(t, err, ErrListen)
		assert.Empty(t, res.Address)
		assert.Zero(t, res.ListenerGeneration)
		assert.Empty(t, Address())

		_, stateErr := SetDeviceState(DeviceForeground)
		assert.ErrorIs(t, stateErr, ErrNotRunning)
	})
}

func TestSetDeviceState_NotRunningAndStopNowDoesNotWaitForBind(t *testing.T) {
	resetState(t)
	defer resetState(t)

	_, err := SetDeviceState(DeviceForeground)
	require.ErrorIs(t, err, ErrNotRunning)

	// After self-shutdown (POST /v1/shutdown), SetDeviceState returns ErrNotRunning.
	managed, err := StartWithResult(Options{
		DataDir:      t.TempDir(),
		ListenAddr:   loopbackEphemeral,
		NodeconfYAML: nodeconfFixture(t),
		Mode:         "managed",
		ControlToken: "tok",
	})
	require.NoError(t, err)
	handleMu.Lock()
	managedDone := handle.done
	handleMu.Unlock()
	req, err := http.NewRequest(http.MethodPost, "http://"+managed.Address+"/v1/shutdown", nil)
	require.NoError(t, err)
	req.Header.Set("X-Any-Control-Token", "tok")
	resp, err := freshHTTPClient().Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	<-managedDone
	_, err = SetDeviceState(DeviceForeground)
	require.ErrorIs(t, err, ErrNotRunning)

	// StopNow never waits for an in-progress Rebind, and the late socket closes.
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var mu sync.Mutex
	var first *controllableListener
	withListenHook(t, func(network, addr string) (net.Listener, error) {
		mu.Lock()
		isFirst := first == nil
		mu.Unlock()
		if isFirst {
			raw, err := net.Listen(network, addr)
			if err != nil {
				return nil, err
			}
			cl := newControllableListener(raw)
			mu.Lock()
			first = cl
			mu.Unlock()
			return cl, nil
		}
		entered <- struct{}{}
		<-release
		return net.Listen(network, addr)
	})

	startRes, err := StartWithResult(Options{
		DataDir:      t.TempDir(),
		ListenAddr:   loopbackEphemeral,
		NodeconfYAML: nodeconfFixture(t),
	})
	require.NoError(t, err)
	handleMu.Lock()
	done := handle.done
	handleMu.Unlock()

	first.killParked()
	stateErr := make(chan error, 1)
	go func() {
		_, err := SetDeviceState(DeviceForeground)
		stateErr <- err
	}()
	<-entered

	begin := time.Now()
	StopNow()
	assert.Less(t, time.Since(begin), time.Second, "StopNow waited on Rebind")

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunWith waited on blocked Rebind")
	}

	close(release)
	require.ErrorIs(t, <-stateErr, ErrNotRunning)
	_, dialErr := net.DialTimeout("tcp", startRes.Address, time.Second)
	require.Error(t, dialErr, "late rebound socket must be closed")
}

func TestSetDeviceState_LifecycleStress(t *testing.T) {
	resetState(t)
	defer resetState(t)

	dir, nc := t.TempDir(), nodeconfFixture(t)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	unexpected := make([]string, 0)

	for i := range 4 {
		wg.Go(func() {
			for n := i; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				state := DeviceBackground
				if n%2 == 0 {
					state = DeviceForeground
				}
				res, err := SetDeviceState(state)
				switch {
				case err == nil:
					if res.Address == "" || res.ListenerGeneration < 1 {
						mu.Lock()
						unexpected = append(unexpected, fmt.Sprintf("bad ok result %+v", res))
						mu.Unlock()
					}
				case errors.Is(err, ErrNotRunning):
				default:
					mu.Lock()
					unexpected = append(unexpected, err.Error())
					mu.Unlock()
				}
			}
		})
	}

	for i := range 25 {
		res, err := StartWithResult(Options{
			DataDir:      dir,
			ListenAddr:   loopbackEphemeral,
			NodeconfYAML: nc,
		})
		require.NoError(t, err)
		assert.NotEmpty(t, res.Address)
		assert.GreaterOrEqual(t, res.ListenerGeneration, int64(1))
		time.Sleep(15 * time.Millisecond)
		Stop(i%2 == 0)
	}

	close(stop)
	wg.Wait()
	assert.Empty(t, unexpected)
}

func TestSetDeviceState_RememberedBeforeStartAndAcrossStop(t *testing.T) {
	type delivery struct {
		state       anysyncsdk.DeviceState
		socketsLost bool
	}
	var mu sync.Mutex
	var got []delivery
	resetGot := func() {
		mu.Lock()
		got = got[:0]
		mu.Unlock()
	}
	snapshotGot := func() []delivery {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
	withDeviceStateObserver(t, func(state anysyncsdk.DeviceState, socketsLost bool) {
		mu.Lock()
		got = append(got, delivery{state: state, socketsLost: socketsLost})
		mu.Unlock()
	})

	opts := func(dir string) Options {
		return Options{DataDir: dir, ListenAddr: loopbackEphemeral, NodeconfYAML: nodeconfFixture(t)}
	}

	t.Run("before first Start", func(t *testing.T) {
		resetState(t)
		defer resetState(t)
		resetGot()

		_, err := SetDeviceState(DeviceBackground)
		require.ErrorIs(t, err, ErrNotRunning)

		res, err := StartWithResult(opts(t.TempDir()))
		require.NoError(t, err)
		assert.Equal(t, int64(1), res.ListenerGeneration)
		bootAccount(t, res.Address)

		calls := snapshotGot()
		require.Len(t, calls, 1)
		assert.Equal(t, anysyncsdk.DeviceBackground, calls[0].state)
		assert.False(t, calls[0].socketsLost)
	})

	t.Run("between Stop and Start", func(t *testing.T) {
		resetState(t)
		defer resetState(t)
		resetGot()

		_, err := StartWithResult(opts(t.TempDir()))
		require.NoError(t, err)
		Stop(true)

		_, err = SetDeviceState(DeviceBackground)
		require.ErrorIs(t, err, ErrNotRunning)

		res, err := StartWithResult(opts(t.TempDir()))
		require.NoError(t, err)
		bootAccount(t, res.Address)

		calls := snapshotGot()
		require.Len(t, calls, 1)
		assert.Equal(t, anysyncsdk.DeviceBackground, calls[0].state)
		assert.False(t, calls[0].socketsLost)
	})

	t.Run("set while running persists across Stop and Start", func(t *testing.T) {
		resetState(t)
		defer resetState(t)
		resetGot()

		_, err := StartWithResult(opts(t.TempDir()))
		require.NoError(t, err)
		_, err = SetDeviceState(DeviceBackground)
		require.NoError(t, err)
		Stop(true)

		res, err := StartWithResult(opts(t.TempDir()))
		require.NoError(t, err)
		bootAccount(t, res.Address)

		calls := snapshotGot()
		require.Len(t, calls, 1)
		assert.Equal(t, anysyncsdk.DeviceBackground, calls[0].state)
		assert.False(t, calls[0].socketsLost)
	})

	t.Run("reaches standalone account booted during Start", func(t *testing.T) {
		resetState(t)
		defer resetState(t)
		dir := t.TempDir()

		// Create an on-disk standalone account first, then stop.
		first, err := StartWithResult(opts(dir))
		require.NoError(t, err)
		bootAccount(t, first.Address)
		Stop(true)

		resetGot()
		_, err = SetDeviceState(DeviceBackground)
		require.ErrorIs(t, err, ErrNotRunning)

		res, err := StartWithResult(opts(dir))
		require.NoError(t, err)
		assert.Equal(t, int64(1), res.ListenerGeneration)

		calls := snapshotGot()
		require.Len(t, calls, 1)
		assert.Equal(t, anysyncsdk.DeviceBackground, calls[0].state)
		assert.False(t, calls[0].socketsLost)
	})

	t.Run("invalid state while stopped does not mutate remembered state", func(t *testing.T) {
		resetState(t)
		defer resetState(t)
		resetGot()

		_, err := SetDeviceState(DeviceState(99))
		require.ErrorIs(t, err, ErrBadOptions)

		res, err := StartWithResult(opts(t.TempDir()))
		require.NoError(t, err)
		bootAccount(t, res.Address)
		assert.Empty(t, snapshotGot())
		Stop(true)

		_, err = SetDeviceState(DeviceBackground)
		require.ErrorIs(t, err, ErrNotRunning)
		_, err = SetDeviceState(DeviceState(99))
		require.ErrorIs(t, err, ErrBadOptions)

		res, err = StartWithResult(opts(t.TempDir()))
		require.NoError(t, err)
		bootAccount(t, res.Address)

		calls := snapshotGot()
		require.Len(t, calls, 1)
		assert.Equal(t, anysyncsdk.DeviceBackground, calls[0].state)
		assert.False(t, calls[0].socketsLost)
	})

	t.Run("pre-Start background overridden mid-Start on standalone account", func(t *testing.T) {
		resetState(t)
		defer resetState(t)
		dir := t.TempDir()

		first, err := StartWithResult(opts(dir))
		require.NoError(t, err)
		bootAccount(t, first.Address)
		Stop(true)

		resetGot()
		_, err = SetDeviceState(DeviceBackground)
		require.ErrorIs(t, err, ErrNotRunning)

		var injected atomic.Bool
		var midErr error
		withListenHook(t, func(network, address string) (net.Listener, error) {
			if injected.CompareAndSwap(false, true) {
				_, midErr = SetDeviceState(DeviceForeground)
			}
			return net.Listen(network, address)
		})

		res, err := StartWithResult(opts(dir))
		require.NoError(t, err)
		require.ErrorIs(t, midErr, ErrNotRunning)
		assert.Equal(t, int64(1), res.ListenerGeneration)

		calls := snapshotGot()
		require.Len(t, calls, 2)
		assert.Equal(t, anysyncsdk.DeviceBackground, calls[0].state)
		assert.False(t, calls[0].socketsLost)
		assert.Equal(t, anysyncsdk.DeviceForeground, calls[1].state)
		assert.False(t, calls[1].socketsLost)
	})

	t.Run("remembered state survives failed Start", func(t *testing.T) {
		resetState(t)
		defer resetState(t)
		resetGot()

		_, err := SetDeviceState(DeviceBackground)
		require.ErrorIs(t, err, ErrNotRunning)

		bad := opts(t.TempDir())
		bad.Mode = "bogus"
		_, err = StartWithResult(bad)
		require.ErrorIs(t, err, ErrBadOptions)

		var failBind atomic.Bool
		failBind.Store(true)
		withListenHook(t, func(network, address string) (net.Listener, error) {
			if failBind.Swap(false) {
				return nil, errors.New("simulated bind failure")
			}
			return net.Listen(network, address)
		})
		_, err = StartWithResult(opts(t.TempDir()))
		require.Error(t, err)
		assert.Equal(t, CodeBootFailed, Code(err))

		res, err := StartWithResult(opts(t.TempDir()))
		require.NoError(t, err)
		bootAccount(t, res.Address)

		calls := snapshotGot()
		require.Len(t, calls, 1)
		assert.Equal(t, anysyncsdk.DeviceBackground, calls[0].state)
		assert.False(t, calls[0].socketsLost)
	})
}
