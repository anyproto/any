package server

import (
	"context"
	"errors"
	"net"
	"sync"
	"syscall"
	"time"
	"weak"

	anysyncsdk "github.com/anyproto/any-sync-sdk"
)

const (
	checkDialTimeout   = time.Second
	checkAcceptMinWait = 50 * time.Millisecond
)

// rebindBackoffs is the pause before each same-port bind attempt after
// closing the dead socket.
var rebindBackoffs = [...]time.Duration{
	0,
	10 * time.Millisecond,
	40 * time.Millisecond,
	100 * time.Millisecond,
}

// relistener wraps a TCP listener for http.Server.Serve so its underlying
// socket can be replaced without stopping the server. Accept exits only
// when Close is called.
type relistener struct {
	inner       net.Listener
	addr        net.Addr
	dialCtx     context.Context
	dialCancel  context.CancelFunc
	cond        *sync.Cond
	accepted    map[string]struct{}
	closedCh    chan struct{}
	listen      func(network, addr string) (net.Listener, error)
	innerSeq    uint64
	listenerGen int64
	rebindMu    sync.Mutex // serializes Rebind; never taken by Close
	checkMu     sync.Mutex // serializes checkAlive; never taken by Close
	mu          sync.Mutex
	closed      bool
	checking    bool
}

func newRelistener(inner net.Listener, listen func(network, addr string) (net.Listener, error)) *relistener {
	if listen == nil {
		listen = net.Listen
	}
	dialCtx, dialCancel := context.WithCancel(context.Background())
	l := &relistener{
		inner:       inner,
		addr:        inner.Addr(),
		dialCtx:     dialCtx,
		dialCancel:  dialCancel,
		accepted:    make(map[string]struct{}, 8),
		closedCh:    make(chan struct{}),
		listen:      listen,
		listenerGen: 1,
	}
	l.cond = sync.NewCond(&l.mu)
	return l
}

// Accept returns connections from the current socket, waiting across
// socket replacements and non-temporary socket failures until Close.
func (l *relistener) Accept() (net.Conn, error) {
	for {
		l.mu.Lock()
		for l.inner == nil && !l.closed {
			l.cond.Wait()
		}
		if l.closed {
			l.mu.Unlock()
			return nil, net.ErrClosed
		}
		inner, seq := l.inner, l.innerSeq
		l.mu.Unlock()

		// A connection accepted from a socket replaced concurrently still
		// completed its handshake and is safe to serve.
		conn, err := inner.Accept()
		if err == nil {
			l.noteAccepted(conn)
			return conn, nil
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Temporary() { //nolint:staticcheck // http.Server backs off on Temporary errors
			return nil, err
		}
		l.mu.Lock()
		if l.innerSeq == seq && !l.closed {
			l.inner = nil
			l.innerSeq++
			l.cond.Broadcast()
			_ = inner.Close()
		}
		l.mu.Unlock()
	}
}

// Rebind closes the current socket and binds a replacement on the same
// port first, falling back to an ephemeral port on the same loopback host.
func (l *relistener) Rebind() (addr net.Addr, gen int64, err error) {
	l.rebindMu.Lock()
	defer l.rebindMu.Unlock()

	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil, 0, net.ErrClosed
	}
	old, prevAddr := l.inner, l.addr
	l.inner = nil
	l.innerSeq++
	l.cond.Broadcast()
	// Close the old socket before releasing l.mu and before rebinding:
	// binding beside an existing or defunct listener fails with EADDRINUSE,
	// and Close must not return while old is still open.
	if old != nil {
		_ = old.Close()
	}
	l.mu.Unlock()

	var next net.Listener
	for _, pause := range rebindBackoffs {
		if pause > 0 {
			timer := time.NewTimer(pause)
			select {
			case <-l.closedCh:
				timer.Stop()
				return nil, 0, net.ErrClosed
			case <-timer.C:
			}
		}
		next, err = l.listen("tcp", prevAddr.String())
		if !errors.Is(err, syscall.EADDRINUSE) {
			break
		}
	}
	if err != nil {
		select {
		case <-l.closedCh:
			return nil, 0, net.ErrClosed
		default:
		}
		host, _, splitErr := net.SplitHostPort(prevAddr.String())
		if splitErr != nil {
			return nil, 0, err
		}
		if next, err = l.listen("tcp", net.JoinHostPort(host, "0")); err != nil {
			select {
			case <-l.closedCh:
				return nil, 0, net.ErrClosed
			default:
				return nil, 0, err
			}
		}
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		_ = next.Close()
		return nil, 0, net.ErrClosed
	}
	l.inner = next
	l.addr = next.Addr()
	l.innerSeq++
	l.listenerGen++
	l.cond.Broadcast()
	return l.addr, l.listenerGen, nil
}

// Close stops Accept permanently and closes the active socket without
// waiting on any concurrent Rebind or checkAlive call.
func (l *relistener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	l.innerSeq++
	close(l.closedCh)
	l.dialCancel()
	l.cond.Broadcast()
	if l.inner == nil {
		return nil
	}
	inner := l.inner
	l.inner = nil
	return inner.Close()
}

// Addr returns the last bound listen address.
func (l *relistener) Addr() net.Addr {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.addr
}

// Generation returns the listener generation, starting at 1 and
// incrementing on each successful replacement.
func (l *relistener) Generation() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.listenerGen
}

// Snapshot returns the bound address and generation atomically.
func (l *relistener) Snapshot() (net.Addr, int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.addr, l.listenerGen
}

// checkAlive dials the listener's own address and confirms this wrapper's
// Accept received that connection, giving the accept wait at least
// minAcceptWait even when the dial consumed most of dialTimeout.
func (l *relistener) checkAlive(dialTimeout, minAcceptWait time.Duration) (alive bool, err error) {
	l.checkMu.Lock()
	defer l.checkMu.Unlock()

	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return false, net.ErrClosed
	}
	if l.inner == nil {
		l.mu.Unlock()
		return false, nil
	}
	seq, addr := l.innerSeq, l.addr.String()
	l.checking = true
	clear(l.accepted)
	l.mu.Unlock()

	defer func() {
		l.mu.Lock()
		l.checking = false
		clear(l.accepted)
		l.mu.Unlock()
	}()

	totalDeadline := time.Now().Add(dialTimeout)
	conn, dialErr := (&net.Dialer{Timeout: dialTimeout}).DialContext(l.dialCtx, "tcp", addr)
	if dialErr != nil {
		l.mu.Lock()
		closed := l.closed
		l.mu.Unlock()
		if closed {
			return false, net.ErrClosed
		}
		return false, nil
	}
	defer conn.Close()

	self := conn.LocalAddr().String()
	wait := max(time.Until(totalDeadline), minAcceptWait)
	acceptDeadline := time.Now().Add(wait)
	var timedOut bool
	timer := time.AfterFunc(wait, func() {
		l.mu.Lock()
		timedOut = true
		l.cond.Broadcast()
		l.mu.Unlock()
	})
	defer timer.Stop()

	l.mu.Lock()
	defer l.mu.Unlock()
	for {
		if l.closed {
			return false, net.ErrClosed
		}
		if _, ok := l.accepted[self]; ok {
			return true, nil
		}
		if l.innerSeq != seq || timedOut || !time.Now().Before(acceptDeadline) {
			return false, nil
		}
		l.cond.Wait()
	}
}

func (l *relistener) noteAccepted(conn net.Conn) {
	ra := conn.RemoteAddr()
	if ra == nil {
		return
	}
	key := ra.String()
	l.mu.Lock()
	if l.checking {
		l.accepted[key] = struct{}{}
		l.cond.Broadcast()
	}
	l.mu.Unlock()
}

// InitialDeviceState seeds a server's remembered device state before any
// account engine boots.
type InitialDeviceState struct {
	Seq   uint64
	State anysyncsdk.DeviceState
}

// Control is an in-process host's handle on a running server.
type Control struct {
	d  *deps
	ln *relistener
	mu sync.Mutex // serializes SetDeviceState; never taken by Close
}

func newControl(d *deps, ln *relistener) *Control {
	return &Control{d: d, ln: ln}
}

// Addr returns the current bound listen address.
func (c *Control) Addr() string {
	return c.ln.Addr().String()
}

// Generation returns the current listener generation (starts at 1).
func (c *Control) Generation() int64 {
	return c.ln.Generation()
}

// Snapshot returns the current bound address and listener generation atomically.
func (c *Control) Snapshot() (string, int64) {
	addr, gen := c.ln.Snapshot()
	return addr.String(), gen
}

// SetDeviceState checks the listening socket, updates the SDK device state
// (or remembers it for future engine boots), and replaces a dead listener.
// seq orders concurrent host reports; 0 always applies.
func (c *Control) SetDeviceState(state anysyncsdk.DeviceState, seq uint64) (addr string, gen int64, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	alive, err := c.ln.checkAlive(checkDialTimeout, checkAcceptMinWait)
	if err != nil {
		return "", 0, err
	}
	c.d.setDeviceState(state, seq, !alive)
	if alive {
		snapAddr, snapGen := c.ln.Snapshot()
		return snapAddr.String(), snapGen, nil
	}
	newAddr, gen, err := c.ln.Rebind()
	if err != nil {
		return "", 0, err
	}
	c.d.setBoundAddr(newAddr.String())
	return newAddr.String(), gen, nil
}

// setDeviceState records the latest host state and delivers it to any
// active SDK (live, waiting login, or booting). A lower non-zero seq never
// overwrites a newer host state.
func (d *deps) setDeviceState(state anysyncsdk.DeviceState, seq uint64, socketsLost bool) {
	d.deviceStateMu.Lock()
	defer d.deviceStateMu.Unlock()

	if !d.deviceStateSet || seq == 0 || seq >= d.deviceStateInputSeq {
		d.deviceStateSet = true
		d.deviceState = state
		if seq > d.deviceStateInputSeq {
			d.deviceStateInputSeq = seq
		}
		d.deviceStateSeq++
	} else if !socketsLost {
		return
	} else {
		state = d.deviceState
		d.deviceStateSeq++
	}
	d.dispatchDeviceStateLocked(state, socketsLost, true)
}

// applyDeviceState replays the remembered host state to an engine's SDK
// when that SDK has not yet observed the latest state sequence.
func (d *deps) applyDeviceState() {
	d.deviceStateMu.Lock()
	defer d.deviceStateMu.Unlock()

	if !d.deviceStateSet {
		return
	}
	d.dispatchDeviceStateLocked(d.deviceState, false, false)
}

func (d *deps) dispatchDeviceStateLocked(state anysyncsdk.DeviceState, socketsLost, force bool) {
	if h := d.enterGate(); h != nil {
		defer d.gate.leave(h)
		d.deliverDeviceStateLocked(d.sdk, state, socketsLost, force)
		return
	}
	// Release openMu before SDK.SetDeviceState (which may synchronously
	// flush connections); SDK.SetDeviceState synchronizes with SDK.Close.
	var loginSDK *anysyncsdk.SDK
	d.openMu.Lock()
	w := d.login.Load()
	if w != nil && !w.eng.done.Load() {
		loginSDK = w.sdk
	}
	d.openMu.Unlock()
	if w != nil {
		d.deliverDeviceStateLocked(loginSDK, state, socketsLost, force)
		return
	}
	// openEngine sets ready before clearing login; re-check the gate so a
	// login-to-open transition between the two reads never drops socketsLost.
	if h := d.enterGate(); h != nil {
		defer d.gate.leave(h)
		d.deliverDeviceStateLocked(d.sdk, state, socketsLost, force)
		return
	}
	if sdk := d.bootingSDK.Load(); sdk != nil {
		d.deliverDeviceStateLocked(sdk, state, socketsLost, force)
	}
}

func (d *deps) deliverDeviceStateLocked(sdk *anysyncsdk.SDK, state anysyncsdk.DeviceState, socketsLost, force bool) {
	if sdk == nil {
		return
	}
	if !force && d.deviceStateSDK.Value() == sdk && d.deviceStateApplied == d.deviceStateSeq {
		return
	}
	sdk.SetDeviceState(state, socketsLost)
	d.deviceStateSDK = weak.Make(sdk)
	d.deviceStateApplied = d.deviceStateSeq
	if d.onDeviceState != nil {
		d.onDeviceState(sdk, state, socketsLost)
	}
}
