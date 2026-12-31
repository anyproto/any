package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	anysyncsdk "github.com/anyproto/any-sync-sdk"
	"github.com/anyproto/any-sync-sdk/auth"
	"github.com/anyproto/any-sync/app/logger"
	"go.uber.org/zap"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/config"
)

const gracefulShutdownDeadline = 10 * time.Second

// RunOptions tweaks server.Run behaviour without bloating its signature.
// All fields are optional and zero-valued by default.
type RunOptions struct {
	// Ready, if non-nil, is invoked once the TCP listener has bound but
	// before Echo starts serving. It receives the actually-bound address
	// (resolving "127.0.0.1:0" to the OS-picked host:port) so embedders
	// like the gomobile wrapper can hand the real port back to the
	// caller. The hook runs on the goroutine that called Run, so keep it
	// quick — long work blocks server startup.
	Ready func(addr string)
	// EngineClosed, if non-nil, runs after each teardown closes an account
	// engine: maybe with authMu held (auth calls wait for it), after Run
	// returns, or concurrently with itself. It must not call the server.
	EngineClosed func()
	// Control, if non-nil, wraps the TCP listener in a replaceable socket
	// and delivers the running server's control handle before Ready fires.
	// Without it, a listener error terminates RunWith.
	Control func(*Control)
	// Listen overrides net.Listen when non-nil.
	Listen func(network, addr string) (net.Listener, error)
	// InitialDeviceState, if non-nil, seeds the server's remembered device
	// state before any account engine boots.
	InitialDeviceState *InitialDeviceState
	// OnDeviceState, if non-nil, observes every SDK.SetDeviceState delivery.
	OnDeviceState func(state anysyncsdk.DeviceState, socketsLost bool)
	// ControlToken is the managed-mode control token an in-process host
	// supplies. Empty on a managed server means "mint one and announce
	// it on stdout" (the CLI / sidecar path). Ignored in standalone.
	ControlToken string
}

// Run starts the HTTP server and blocks until ctx is cancelled or
// POST /v1/shutdown is called. Caller is responsible for installing
// signal handlers and cancelling ctx accordingly.
//
// When the data dir resolves to an account (root wallet, sole
// per-account dir, or an explicit selector) its engine — wallet, SDK,
// indexer — boots before the listener binds, so failures surface
// before any request is accepted. With no account to boot the server
// starts UNAUTHORIZED: every /v1 route except health/shutdown/auth
// returns 401 auth.required until POST /v1/auth creates or selects an
// account and boots the engine in place.
func Run(ctx context.Context, cfg config.Config) error {
	return RunWith(ctx, cfg, RunOptions{})
}

// RunWith is Run plus a hook surface. Embedders (gomobile) use this to
// learn the bound address synchronously and surface bind / wallet / SDK
// errors before returning.
func RunWith(ctx context.Context, cfg config.Config, opts RunOptions) error {
	logConfigOnce.Do(cfg.Log.ApplyGlobal)
	lg := logger.NewNamed("server")

	if err := ValidateLoopback(cfg.Listen.Addr); err != nil {
		return err
	}

	root, err := config.EnsureDataDir(cfg.DataDir)
	if err != nil {
		return err
	}

	// The embedded path assembles its config directly (no config.Load),
	// so normalize the mode here as well.
	if cfg.Mode, err = config.ParseMode(cfg.Mode); err != nil {
		return err
	}
	networkId, err := pinNodeconf(&cfg)
	if err != nil {
		return err
	}
	// A managed server never resolves an account from disk: the host
	// states it on POST /v1/auth every boot. A minted control token is
	// announced after LISTENING so only the spawning parent can read it.
	var (
		controlToken string
		mintedToken  bool
	)
	if cfg.Managed() {
		controlToken = opts.ControlToken
		if controlToken == "" {
			controlToken = mintToken()
			mintedToken = true
		}
	}

	var identity *Identity
	var noIdentity *ErrNoIdentity
	if !cfg.Managed() {
		identity, err = ResolveIdentity(cfg, root)
		if errors.As(err, &noIdentity) {
			identity = nil
		} else if err != nil {
			return err
		}
	}

	// The embedded usecase catalog is validated before anything boots:
	// a broken entry is a build defect, not a runtime condition to serve
	// around (`make catalog-validate` catches it in CI).
	if _, err := embeddedUsecaseCatalog(); err != nil {
		return fmt.Errorf("usecase catalog: %w", err)
	}

	shutdown := make(chan struct{}, 1)

	deps := &deps{
		startedAt:    time.Now().UTC(),
		networkId:    networkId,
		shutdown:     shutdown,
		root:         root,
		cfg:          cfg,
		runCtx:       ctx,
		controlToken: controlToken,
		engineClosed: opts.EngineClosed,
	}
	if opts.OnDeviceState != nil {
		onState := opts.OnDeviceState
		deps.onDeviceState = func(_ *anysyncsdk.SDK, state anysyncsdk.DeviceState, socketsLost bool) {
			onState(state, socketsLost)
		}
	}
	if opts.InitialDeviceState != nil {
		deps.deviceStateSet = true
		deps.deviceState = opts.InitialDeviceState.State
		deps.deviceStateSeq = 1
		deps.deviceStateInputSeq = opts.InitialDeviceState.Seq
	}
	logPairingRelayConfig(cfg)
	// Covers every early return past a successful boot (a bind
	// failure, for one): pairing stops first so no background boot
	// races teardown, then the engine's goroutines are joined and its
	// resources released. A no-op after the explicit teardown below.
	defer func() {
		deps.beginShutdown()
		deps.stopPairing()
		deps.teardownEngine(lg, api.SubscribeClosedServerShutdown)
	}()

	switch {
	case identity != nil:
		// Existing wallets ignore the seed entirely; the index matters
		// only for the wallet-override path, where a missing file is
		// freshly generated — at the any default, consistent with init.
		if _, err := deps.bootAccount(identity, fileCredential(cfg, identity.WalletPath, walletSeed{index: auth.DefaultAccountIndex})); err != nil {
			return err
		}
	case cfg.Managed():
		lg.Info("managed mode — starting unauthorized, waiting for the host's POST /v1/auth")
	default:
		lg.Info("no account selected — starting unauthorized, waiting for POST /v1/auth",
			zap.Strings("available", noIdentity.Accounts))
	}

	e := buildEcho(deps)

	// Bind explicitly so the RESOLVED address is known before serving —
	// `--addr 127.0.0.1:0` asks the kernel for an ephemeral port, and the
	// desktop shell needs the real one.
	listen := opts.Listen
	if listen == nil {
		listen = net.Listen
	}
	ln, err := listen("tcp", cfg.Listen.Addr)
	if err != nil {
		return err
	}
	if opts.Control != nil {
		rl := newRelistener(ln, listen)
		ln = rl
		opts.Control(newControl(deps, rl))
	}
	defer func() { _ = ln.Close() }()
	e.Listener = ln
	boundAddr := ln.Addr().String()
	tokenFile := config.ServerTokenPath(root, ln.Addr().(*net.TCPAddr).AddrPort())
	if cfg.Managed() {
		// The CLI would send what a killed standalone server left here.
		_ = os.Remove(tokenFile)
	} else if err := deps.writeServerToken(tokenFile); err != nil {
		return fmt.Errorf("server token file: %w", err)
	}
	// Record the address for the CLI: now for an engine booted before
	// the bind, and in publishEngine for every later boot.
	deps.setBoundAddr(boundAddr)
	if opts.Ready != nil {
		opts.Ready(boundAddr)
	}

	serveErr := make(chan error, 1)
	go func() {
		if err := e.Start(""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
			return
		}
		serveErr <- nil
	}()
	// Do not change this line: the desktop shell (any-ui PR-095 / PR #162)
	// parses it as its port handshake + readiness gate.
	fmt.Printf("LISTENING %s\n", boundAddr)
	if mintedToken {
		// Second line of the same handshake: the parent owns the pipe,
		// so nobody else can read the token. Never logged.
		fmt.Printf("CONTROL_TOKEN %s\n", controlToken)
	}
	lg.Info("listening", zap.String("addr", boundAddr), zap.String("account", deps.accountID()), zap.String("mode", cfg.Mode), zap.String("networkId", networkId))
	// Gated by the same flag as the /ui route mount (routes.go), so the
	// advertised URL never outlives the handler. Silent on headless
	// (app-embedded) boots — IOS-116.
	if deps.cfg.WebUIEnabled() {
		lg.Info("web ui", zap.String("url", "http://"+boundAddr+"/ui"))
	}

	select {
	case <-ctx.Done():
		lg.Info("shutdown: context cancelled")
	case <-shutdown:
		lg.Info("shutdown: POST /v1/shutdown")
	case err := <-serveErr:
		_ = os.Remove(tokenFile)
		return fmt.Errorf("listen: %w", err)
	}
	// Before the address is free: its next server writes a file of this name.
	_ = os.Remove(tokenFile)

	// Stop pairing before engine teardown so an in-flight standalone
	// pairing boot either completes before teardown or is refused by
	// shuttingDown, never racing teardownEngine.
	deps.beginShutdown()
	deps.stopPairing()
	// Tear the engine down first so streaming handlers write their
	// final `closed` frame and every in-flight request drains before
	// the listener tears the socket down (bounded by
	// gracefulShutdownDeadline inside). Then e.Shutdown stops accepting
	// new connections and waits for whatever is left.
	deps.teardownEngine(lg, api.SubscribeClosedServerShutdown)
	// A GET /v1/auth?wait with no engine to tear down would hold
	// e.Shutdown until its cap.
	deps.authWatch.close()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), gracefulShutdownDeadline)
	defer cancel()
	if err := e.Shutdown(shutdownCtx); err != nil {
		lg.Warn("graceful shutdown", zap.Error(err))
	}
	// Close ln explicitly and wait for e.Start to exit in case Shutdown
	// ran before the serve goroutine registered ln with http.Server.
	_ = ln.Close()
	<-serveErr
	return nil
}

func logPairingRelayConfig(cfg config.Config) {
	switch {
	case cfg.P2P.HasFilteredOnlyPairingRelays():
		pairLog.Warn(pairFilteredRelaysWarn)
	case cfg.P2P.HasSkippedPairingRelays():
		pairLog.Warn(pairSkippedRelaysWarn)
	}
}
