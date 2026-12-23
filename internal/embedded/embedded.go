// Package embedded is the shared, build-tag-free lifecycle core for
// embedding the `any` HTTP server inside a host process. Both mobile
// binding shims sit on top of it: the gomobile `mobile` package
// (`mobile/android`) and the c-archive shim (`mobile/ios`). Each shim is a thin
// host-idiom adapter; this package owns the real logic so it is exercised
// once by a single host-runnable test suite.
//
// What it owns:
//   - a mutex-guarded, single-server-per-process singleton with a
//     double-start guard;
//   - a drain (`stopping`) channel so a fast restart waits for a prior
//     stop's teardown before re-booting on the same data dir (otherwise a
//     background->foreground restart could run two engines against one
//     data dir);
//   - the GOMEMLIMIT soft cap via debug.SetMemoryLimit (iOS jetsam AND
//     Android's low-memory killer), and returning freed heap to the OS
//     once an engine closes and on Trim;
//   - config assembly: config.Defaults() + DataDir + Listen.Addr +
//     Network.Nodeconf + index policy (Embedder="none": FTS only) +
//     headless (WebUI.Enabled=false) +
//     the push node peer (Options.PushPeerId/PushAddrs → cfg.Push);
//   - the run via main's canonical embedder seam, server.RunWith.
//
// The embedded path never reads config.yaml or ANY_* env — the host owns
// every input and passes it explicitly through Options. Env in a mobile
// app process is not a configuration channel.
//
// It installs NO os/signal handlers — the caller owns the lifecycle.
package embedded

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/anyproto/any/internal/config"
	"github.com/anyproto/any/internal/server"
	"github.com/anyproto/any/internal/version"
)

// Exported sentinel errors. Code maps them, and every other Start error,
// to the start code both mobile shims return (codes.go).
//
// An empty nodeconfYAML is not an error: it selects the embedded
// production nodeconf, the same default the CLI and desktop sidecar boot
// on. Hosts pass YAML only to override the network.
var (
	// ErrAlreadyRunning: a server is already started in this process. The
	// caller must Stop the current one before starting again.
	ErrAlreadyRunning = errors.New("embedded: server already running")
	// ErrBadDataDir: the data directory argument is empty, or could not be
	// resolved / created (bad path, unwritable parent).
	ErrBadDataDir = errors.New("embedded: bad data directory")
	// ErrBadOptions: an Options field the host controls is invalid — an
	// unknown Mode, managed mode without a ControlToken, or a NodeconfYAML
	// that isn't YAML or names no networkId.
	ErrBadOptions = errors.New("embedded: bad options")
)

// BootError wraps a failure after the config validated: engine or
// account boot, listener bind, or a config the runtime rejected. Code
// maps it by its cause, CodeBootFailed when the cause has no code.
type BootError struct{ Err error }

func (e *BootError) Error() string {
	if e.Err == nil {
		return "embedded: server boot failed"
	}
	return "embedded: server boot failed: " + e.Err.Error()
}

func (e *BootError) Unwrap() error { return e.Err }

// gomemlimitBytes is the GOMEMLIMIT soft cap applied at the start of
// Start so Go's GC pacing keeps RSS clear of iOS jetsam and Android's
// low-memory killer.
//
// The cap must sit well above the live heap of a large account, or the
// runtime enters limit-driven collection: a cycle per fraction of a
// megabyte allocated, each marking the whole live heap, at the GC CPU
// limiter's 50% of every core. A 22-space account holds ~250 MB live
// (any-store v2 page buffers alone are ~120 MB), so 256 MiB measured
// 15 GC cycles/s and 4 of 8 cores in mark work for the whole cold sync.
// 2 GiB leaves normal GOGC pacing in charge and still bounds a runaway.
const gomemlimitBytes = 2 << 30 // 2 GiB

// handle is the package-level, mutex-guarded server handle. Only one
// server runs per process; Start guards against a double-start, and the
// stop paths reach the running server through this.
var (
	handleMu sync.Mutex
	handle   *serverHandle
	// stopping is the done channel of a stopped server whose run goroutine
	// may still be tearing down — after StopNow, or during a graceful Stop
	// on another thread. The next Start waits on it, so two engines never
	// run against one data dir.
	stopping chan struct{}
)

type serverHandle struct {
	cancel context.CancelFunc // cancels the RunWith ctx
	done   chan struct{}      // closed when RunWith returns
	addr   string             // the bound listen address (host:port)
}

// Options are the host-supplied inputs for Start. The embedded path has
// no config file and no env — every knob a host can turn crosses this
// struct explicitly.
type Options struct {
	// DataDir is the server's data root (Context.getFilesDir() on
	// Android, the app container on iOS). Required.
	DataDir string
	// ListenAddr is the loopback listen address; "127.0.0.1:0" lets the
	// OS pick a free port (read it back with Address()).
	ListenAddr string
	// NodeconfYAML is the any-sync network config contents (staging/prod
	// yml). Empty selects the embedded production nodeconf.
	NodeconfYAML string
	// PushPeerId is the push node's peer id. The push node is a
	// direct out-of-band peer, deliberately NOT part of NodeconfYAML —
	// but it pairs with the nodeconf choice (staging vs prod), so the
	// host supplies both from the same place. With PushAddrs and
	// NodeconfYAML also empty, the production push node applies;
	// otherwise empty = push stays off (409 push.disabled).
	PushPeerId string
	// PushAddrs are the push node's dial addresses, comma-separated —
	// the same format ANY_PUSH_ADDRS parses, e.g.
	// "quic://host:port" or "host:port,host2:port2". A host-named push
	// node needs both PushPeerId and PushAddrs (see PushPeerId).
	PushAddrs string
	// GlobalP2PEnabled overrides the internet-wide p2p layer: an iroh
	// UDP endpoint, a permanent relay session, and a dialable ticket
	// published into the records of every space this account holds.
	// nil takes the same default the CLI gets — on when the host
	// supplied no NodeconfYAML, i.e. the production network. A host
	// that does not want the endpoint sets this to false; there is no
	// config file or env on this path, so this struct is the only way
	// to say so. Publishing a ticket is one-way (docs/30-global-p2p.md
	// § Advertising is a one-way door), so a host that is unsure
	// should decide before the first boot, not after.
	GlobalP2PEnabled *bool

	// Mode is the server ownership mode: "" / "standalone" (the account
	// resolves from the wallet on disk) or "managed" (the host states
	// the account over POST /v1/auth on every boot, keys never touch
	// disk, and logout / switch / shutdown are allowed behind
	// ControlToken). Fixed for the server's lifetime.
	Mode string
	// LocalDiscovery is p2p.localDiscovery: whether mDNS announce and
	// browse start with the engine. nil resolves per platform and mode
	// (config.LocalDiscoveryEnabled). An embedded host that owns a
	// Local Network permission flow passes false here rather than over
	// HTTP: a standalone server with an account on disk boots before the
	// listener is up, so a PUT /v1/local-discovery could not precede it.
	LocalDiscovery *bool
	// ControlToken gates the managed control operations (POST/DELETE
	// /v1/auth, POST /v1/shutdown, PUT /v1/local-discovery). Required
	// when Mode is "managed":
	// an in-process host has no stdout handshake to receive a minted
	// one, and without a token any other process on the device could
	// switch the account. Ignored in standalone.
	ControlToken string
}

// validateOptions checks the host-controlled fields that have no
// filesystem side to fail on. Split from assembleConfig so the
// assembly stays infallible.
func validateOptions(opts Options) error {
	mode, err := config.ParseMode(opts.Mode)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBadOptions, err)
	}
	if mode == config.ModeManaged && strings.TrimSpace(opts.ControlToken) == "" {
		return fmt.Errorf("%w: managed mode requires ControlToken", ErrBadOptions)
	}
	if nc := strings.TrimSpace(opts.NodeconfYAML); nc != "" {
		if _, err := config.NodeconfNetworkId([]byte(nc)); err != nil {
			return fmt.Errorf("%w: %w", ErrBadOptions, err)
		}
	}
	return nil
}

// assembleConfig builds the embedded boot config from validated Options.
// Split from Start so the assembly rules (index policy, headless,
// push-node threading) are unit-testable without booting an engine.
func assembleConfig(opts Options) config.Config {
	cfg := config.Defaults()
	cfg.DataDir = opts.DataDir
	cfg.Listen.Addr = opts.ListenAddr
	// Already validated by Start; "" normalizes to standalone.
	cfg.Mode, _ = config.ParseMode(opts.Mode)
	// Trimmed so a whitespace-only string counts as "not supplied" and
	// falls through to config's embedded production default, rather than
	// reaching any-sync as an unparseable conf.
	cfg.Network.Nodeconf = strings.TrimSpace(opts.NodeconfYAML)
	// FTS-only index policy, not a host parameter: "none" makes the
	// embedder factory return a true-nil, so no vector pipeline runs
	// in-process. Index.Enabled keeps its config.Defaults() value (on).
	cfg.Index.Embedder = "none"
	// Every in-process boot is headless — no /ui debug harness, no
	// advertising log.
	cfg.WebUI.Enabled = false
	// Push node: plain field fill — the config.Push tristate does
	// the enablement on its own (nil Enabled + non-empty PeerId + addrs ⇒
	// Active). Empty inputs leave the defaults for ApplyPushDefaults.
	cfg.Push.PeerId = opts.PushPeerId
	cfg.Push.Addrs = splitAddrs(opts.PushAddrs)
	cfg.P2P.LocalDiscovery = opts.LocalDiscovery
	// Same rule the CLI gets from config.Load: a host that supplied
	// neither a push node nor a network lands on the production pair.
	config.ApplyPushDefaults(&cfg)
	// Global p2p rides the same pairing: a host that supplied no
	// NodeconfYAML gets the layer, and GlobalP2PEnabled is how it says
	// otherwise, since this path reads neither a config file nor ANY_* env.
	config.ApplyGlobalP2PDefaults(&cfg)
	if opts.GlobalP2PEnabled != nil {
		v := *opts.GlobalP2PEnabled
		cfg.P2P.Global.Enabled = &v
	}
	return cfg
}

// splitAddrs splits a comma-separated address list into trimmed,
// non-empty entries — the same semantics config's ANY_PUSH_ADDRS
// parsing applies, kept here so both mobile shims share one
// implementation instead of each parsing host input.
func splitAddrs(v string) []string {
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Start boots the embedded server with its data under opts.DataDir,
// listening on opts.ListenAddr, joining the network described by
// opts.NodeconfYAML (see Options for the full input contract). It blocks
// until the listener binds — returning the bound address — or boot fails,
// returning one of the package's typed errors (ErrAlreadyRunning,
// ErrBadDataDir, ErrBadOptions or a *BootError); Code maps it.
func Start(opts Options) (string, error) {
	// Soft memory cap, applied unconditionally at start so it is in force
	// before the engine allocates. SetMemoryLimit's argument is a soft
	// GOMEMLIMIT in bytes; -1 leaves it unchanged (used to read it back).
	debug.SetMemoryLimit(gomemlimitBytes)

	handleMu.Lock()
	if handle != nil {
		handleMu.Unlock()
		return "", ErrAlreadyRunning
	}
	prev := stopping
	handleMu.Unlock()

	// A prior stop's teardown may still hold the data dir: StopNow returns
	// before it ends, and a graceful Stop may run on another thread. Wait
	// for it, so a fast restart can't run two engines on one data dir.
	if prev != nil {
		<-prev
	}

	if opts.DataDir == "" {
		return "", ErrBadDataDir
	}
	if err := validateOptions(opts); err != nil {
		return "", err
	}
	if _, err := config.EnsureDataDir(opts.DataDir); err != nil {
		return "", fmt.Errorf("%w: %w", ErrBadDataDir, err)
	}

	cfg := assembleConfig(opts)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	ready := make(chan string, 1) // delivers the bound addr once
	runErr := make(chan error, 1) // delivers RunWith's return

	// Read once: a late engine close runs the hook after Start returns.
	free := freeOSMemory
	var freed atomic.Bool
	var exited bool // guarded by handleMu
	go func() {
		defer func() {
			handleMu.Lock()
			exited = true
			if handle != nil && handle.done == done {
				handle = nil
			}
			handleMu.Unlock()
			close(done)
		}()
		err := server.RunWith(ctx, cfg, server.RunOptions{
			Ready:        func(addr string) { ready <- addr },
			ControlToken: strings.TrimSpace(opts.ControlToken),
			// A closed engine's heap is garbage. A suspended host runs no
			// GC, so return it to the OS before the host can suspend.
			EngineClosed: func() { freed.Store(true); free() },
		})
		runErr <- err
	}()

	// Block until the listener binds (success) or boot errors out before
	// binding.
	select {
	case addr := <-ready:
		h := &serverHandle{cancel: cancel, done: done, addr: addr}
		handleMu.Lock()
		if !exited {
			handle = h
		}
		handleMu.Unlock()
		return addr, nil
	case err := <-runErr:
		// RunWith returned before Ready fired: boot failed before the
		// listener bound. Drain the goroutine and report. (A serve-loop
		// failure AFTER binding can't reach here — Ready has already
		// delivered the addr and Start has returned it.)
		cancel()
		<-done
		if !freed.Load() {
			free() // a failed boot may have opened the SDK
		}
		if err == nil {
			err = errors.New("server exited without binding")
		}
		return "", &BootError{Err: err}
	}
}

// Stop tears down the running server. When graceful, it cancels the run
// context and waits for RunWith to return (Echo's graceful drain) and for
// the closed engine's heap to go back to the OS (later, if a request
// outlives the drain); when
// not graceful, it cancels the context and returns without waiting for a
// clean drain so the hard-stop path stays bounded for the iOS background-
// task expiration handler. Either way the handle is cleared so a
// subsequent Start is clean.
//
// Either path records the teardown in `stopping` before it clears the
// handle, so a Start on another thread — during a graceful drain too —
// waits for it rather than run two engines against one data dir. Safe to
// call when no server is running.
func Stop(graceful bool) {
	handleMu.Lock()
	h := handle
	handle = nil
	if h == nil {
		handleMu.Unlock()
		return
	}
	stopping = h.done
	go func() {
		<-h.done
		handleMu.Lock()
		if stopping == h.done {
			stopping = nil
		}
		handleMu.Unlock()
	}()
	handleMu.Unlock()

	h.cancel()
	if graceful {
		// Wait for RunWith to fully return — Echo's graceful shutdown
		// closed the listener and drained in-flight handlers.
		<-h.done
	}
	// Non-graceful: ctx is cancelled (which unblocks RunWith's select and
	// triggers shutdown); we return immediately without waiting on h.done
	// so the caller's deadline is never at our mercy. The teardown
	// continues in the background and is tracked via `stopping`.
}

// StopNow hard-stops the server and returns promptly (well under 1s): it
// cancels the run context to force the listener closed but does NOT wait
// for a clean drain. The iOS beginBackgroundTask expiration handler calls
// this synchronously, so it must not block on shutdown.
func StopNow() { Stop(false) }

// Address returns the actually-bound listen address (host:port). Differs
// from the listenAddr passed to Start when ":0" was used and the OS
// picked a port. Empty when the server is not running.
func Address() string {
	handleMu.Lock()
	defer handleMu.Unlock()
	if handle == nil {
		return ""
	}
	return handle.addr
}

// Trim returns the heap the server no longer uses to the OS at once. The
// host calls it on a low-memory warning. It blocks for two garbage
// collections, so call it off the UI thread. Safe when not running.
func Trim() { freeOSMemory() }

// freeOSMemory is a var so tests can count the calls. Two collections:
// any-store returns page buffers to a sync.Pool, and the first one only
// moves the pool into its victim cache.
var freeOSMemory = func() {
	runtime.GC()
	debug.FreeOSMemory()
}

// DumpGoroutines writes every goroutine's stack to path, replacing the
// file only once the dump is complete. The host calls it when a stop
// overruns its deadline; it needs no listener.
func DumpGoroutines(path string) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	err = pprof.Lookup("goroutine").WriteTo(f, 2)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// Version returns the build-stamped version string ("any <version>
// (commit <sha>, built <ts>)").
func Version() string { return version.String() }
