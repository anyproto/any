package server

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/labstack/echo/v4"

	anysyncsdk "github.com/anyproto/any-sync-sdk"
	"github.com/anyproto/any-sync-sdk/space"
	"github.com/anyproto/any-sync/util/crypto"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/bundles"
	"github.com/anyproto/any/internal/config"
	"github.com/anyproto/any/internal/indexer"
	"github.com/anyproto/any/internal/localstore"
	"github.com/anyproto/any/internal/push"
	"github.com/anyproto/any/internal/version"
)

// deps is the per-process bundle of objects routes need: an account id
// for /health, the start time, the shutdown signal, and a live SDK
// handle once the SDK slice landed. It is built once in server.Run and
// shared across all routes via closures registered on echo.
//
// The engine gate + shutdownCtx pair coordinates engine teardown
// (process exit, DELETE /v1/auth, an account switch): every request
// and stream runs inside the gate, teardown cancels shutdownCtx so
// they unwind — streams emit their terminal frame — and drains the
// gate before the engine's resources are released (engine.go).
type deps struct {
	account    string
	accountDir string
	startedAt  time.Time
	// networkId is the pinned nodeconf's networkId (pinNodeconf), fixed
	// for the process lifetime.
	networkId string
	// shutdown signals server.Run to begin graceful teardown. Receives at
	// most one value; subsequent sends are dropped by the non-blocking send.
	shutdown chan<- struct{}
	sdk      *anysyncsdk.SDK
	// signKey is the booted account's signing key (handlers_access.go).
	signKey crypto.PrivKey
	// derived is the derived-space registry resolved against the booted
	// account (derivedspaces.go) — set with sdk, published by ready.
	derived []resolvedDerivedSpace

	// installs drives the per-space bundle installs and carries their
	// loser verdicts across requests. Created lazily
	// via bundleResolver() — it has no engine/SDK dependency, so every
	// deps construction path gets one with no explicit wiring.
	installsOnce sync.Once
	installs     *bundles.Resolver
	// catalog overrides the embedded usecase catalog — tests only;
	// nil means the compiled embedded one (server/catalog.go).
	catalog *compiledCatalog

	// localDiscovery is the host's answer to PUT /v1/local-discovery
	// (local_discovery.go), nil until one is given. On deps rather than
	// on the engine so it survives logout and account switches, and can
	// be given before the first boot.
	//
	// It exists because the server cannot find out for itself whether
	// it may use the local network: the SDK's mDNS driver is raw-socket
	// Go, macOS drops local-network packets at a filter without
	// reporting anything, and the Local Network prompt fires on the
	// first multicast send, so only the host that runs Apple's own
	// stack knows when to ask and what the user answered. "Off" and
	// "the OS said no" both mean "do not scan"; the client knows which.
	localDiscovery atomic.Pointer[bool]
	// bootingSDK is the SDK of the engine currently booting, from the
	// moment it opens until the engine is published or the boot fails,
	// so a local-discovery statement reaches it without waiting for
	// the rest of the boot. Nil otherwise.
	bootingSDK atomic.Pointer[anysyncsdk.SDK]

	// events is the account-wide in-memory event bus hub
	// (POST /v1/events → GET /v1/events/subscribe). Created lazily via
	// eventsHub() so every deps construction path gets one with no
	// explicit wiring — it has no engine/SDK dependency.
	eventsOnce sync.Once
	events     *eventHub
	// procs is the live process view over process.* events
	// (GET /v1/processes) — created in the same once as the hub so its
	// tap never misses a publish. Access via processes().
	procs *processRegistry

	// bridge refcounts SSE event filters into SDK pub/sub interests for
	// the account/space scopes (created lazily via eventsNet — only
	// reached behind the ready guard, so sdk is non-nil).
	bridgeOnce sync.Once
	bridge     *eventsBridge

	// indexer is the search indexer (FTS + vector over the chunker
	// feed). Nil when index.enabled is false — the search endpoint then
	// returns index.disabled.
	indexer *indexer.Indexer

	// push is the push-notification service (device token +
	// subscription sync + notify queue). Nil when push is disabled or
	// no push node is configured — the /v1/push endpoints then return
	// 409 push.disabled.
	push *push.Service

	// local is the device-local, non-CRDT collection store sharing the
	// SDK's sdk.db under the "l_" tag (handlers_local.go). Nil when
	// local.enabled is false — the /v1/local endpoints then return 409
	// local.disabled; existing collections stay untouched on disk.
	local *localstore.Store

	// keys holds the open account's keys (keys.go); nil without an account.
	// Atomic because checkToken reads it outside the gate.
	keys atomic.Pointer[keyStore]

	// shutdownCtx is the LIVE ENGINE's context: it cancels when that
	// engine's teardown begins (process exit, logout, account switch).
	// Streaming handlers select on Done to write their final `closed`
	// frame and exit; engine goroutines return on it. Nil while
	// unauthorized and in tests that never boot — SSE handlers fall
	// back to a never-cancel context. Swapped only between gate
	// drains, so a handler inside the gate sees one value.
	shutdownCtx context.Context

	// ready flips to true once an engine (wallet + SDK + indexer) is
	// live and false as the first step of its teardown. Until then the
	// /v1 guard middleware rejects every route except
	// health/shutdown/auth with 401 auth.required (503
	// auth.login_pending for a waiting login, except the deletion revert
	// and access-code redemption, which run on the login's own SDK/key),
	// so handlers never observe a nil sdk. The store happens after the
	// engine fields
	// above are populated; the middleware's atomic load is the acquire
	// edge that makes them visible. Tests building deps by hand must
	// set it (newTestDeps does).
	ready atomic.Bool
	// gate counts the requests and streams executing against the live
	// engine; teardown closes and drains it before touching the
	// fields above (gate.go). Zero value = open.
	gate engineGate
	// login is set while the published engine is a login waiting for
	// the account's first sync (loginstate.go); ready is false then.
	login atomic.Pointer[loginWait]
	// authWatch numbers the GET /v1/auth reply for its long-poll:
	// every write of ready, login or a login sample bumps it.
	authWatch authWatch
	// firstSync overrides what a waiting login waits for — tests only;
	// nil means the SDK's WaitListSynced.
	firstSync func(ctx context.Context, sdk *anysyncsdk.SDK) error
	// openMu orders openEngine, which a waiting login reaches from an
	// engine goroutine, and the login sampler's store against the first
	// step of a teardown. Never held across a wait.
	openMu sync.Mutex

	// authMu serializes engine lifecycle: boot (POST /v1/auth vs.
	// server.Run), teardown (shutdown, DELETE /v1/auth) and the switch
	// that chains the two. Never taken by a request handler — teardown
	// holds it while draining the gate. eng is the live engine;
	// shuttingDown refuses new boots once process shutdown starts.
	authMu       sync.Mutex
	eng          *engine
	shuttingDown bool

	// pairing coordinates active joiner and holder device-pairing
	// sessions. Created lazily via pairingMgr().
	pairingOnce sync.Once
	pairing     atomic.Pointer[pairingManager]

	// tornWallets stores pre-upgrade seed-only wallet bytes only while an
	// in-process seed-to-phrase upgrade write left a torn file on disk.
	tornWalletsMu sync.Mutex
	tornWallets   map[string]tornWalletEntry

	// Boot inputs for the deferred-auth path: the resolved root data
	// dir, the effective config and the server's run context (engine
	// lifetime exceeds any single request, so boots don't run on
	// request contexts).
	root   string
	cfg    config.Config
	runCtx context.Context

	// controlToken opens the accessControl routes of a managed server;
	// empty on a standalone one, whose owner has a Bearer token instead
	// (servertoken.go).
	controlToken string
	// tokens are the Bearer tokens the server accepts (tokens.go).
	tokens tokenStore
	// engineClosed is RunOptions.EngineClosed.
	engineClosed func()
	// boundAddr is the listener's resolved address and addrDir is the live
	// engine's dir whose server.addr tracks it. addrMu is standalone: a
	// rebind must not wait on authMu, which boot and teardown hold.
	addrMu    sync.Mutex
	boundAddr string
	addrDir   string

	// deviceState* holds the host's latest foreground/background state so
	// it reaches engines booted later without taking authMu.
	deviceStateMu       sync.Mutex
	deviceStateSDK      weak.Pointer[anysyncsdk.SDK]
	onDeviceState       func(sdk *anysyncsdk.SDK, state anysyncsdk.DeviceState, socketsLost bool) // tests only
	deviceStateSeq      uint64
	deviceStateInputSeq uint64
	deviceStateApplied  uint64
	deviceState         anysyncsdk.DeviceState
	deviceStateSet      bool

	lastManualGrantRefresh atomic.Int64
}

func (d *deps) setBoundAddr(addr string) {
	d.addrMu.Lock()
	defer d.addrMu.Unlock()
	d.boundAddr = addr
	if d.addrDir != "" {
		writeAddrFile(d.addrDir, addr)
	}
}

// recordAddrIn points server.addr updates at dir; "" stops tracking.
func (d *deps) recordAddrIn(dir string) {
	d.addrMu.Lock()
	defer d.addrMu.Unlock()
	d.addrDir = dir
	if dir != "" && d.boundAddr != "" {
		writeAddrFile(dir, d.boundAddr)
	}
}

func (d *deps) refreshGrantsOnManualSync(spaceId string) {
	if d.sdk == nil || d.sdk.Account().CanWrite(space.GrantPermSyncWrite, spaceId) {
		return
	}
	now := monoNano()
	for {
		prev := d.lastManualGrantRefresh.Load()
		if prev != 0 && now-prev < int64(manualGrantRefreshMinInterval) {
			return
		}
		if d.lastManualGrantRefresh.CompareAndSwap(prev, now) {
			d.sdk.Account().RefreshGrants()
			return
		}
	}
}

// accountID returns the booted account id, or "" while unauthorized.
// Health and auth status run outside the guard middleware, so the read
// takes the gate itself: a teardown in progress answers "".
func (d *deps) accountID() string {
	account, _ := d.accountAndPeerID()
	return account
}

// accountAndPeerID returns the booted account id and device peer id
// under a single gate hold, or ("", "") while unauthorized.
func (d *deps) accountAndPeerID() (accountId, peerId string) {
	h := d.enterGate()
	if h == nil {
		return "", ""
	}
	defer d.gate.leave(h)
	if d.sdk == nil {
		return d.account, ""
	}
	return d.account, d.sdk.PeerId()
}

// bootstrapping reports whether the booted SDK's background boot pass
// (eager space loading + offline catch-up) is still running. False
// while unauthorized and once the pass completes. Gate-scoped like
// accountID: the sdk field is stable for the duration of the read.
func (d *deps) bootstrapping() bool {
	h := d.enterGate()
	if h == nil {
		return false
	}
	defer d.gate.leave(h)
	if d.sdk == nil {
		return false
	}
	select {
	case <-d.sdk.BootstrapDone():
		return false
	default:
		return true
	}
}

// @Summary		Health check
// @Description	On a server that requires tokens, a call without one gets `status`, `version` and `tokensRequired` only.
// @Tags			system
// @Produce		json
// @Success		200	{object}	api.HealthResponse
// @Router			/health [get]
func (d *deps) health(c echo.Context) error {
	public := api.HealthPublic{Status: "ok", Version: version.String(), TokensRequired: d.cfg.Auth.RequireTokens}
	if d.cfg.Auth.RequireTokens && requestToken(c) == nil {
		return c.JSON(http.StatusOK, public)
	}
	account, login := d.authState()
	return c.JSON(http.StatusOK, api.HealthResponse{
		HealthPublic:  public,
		StartedAt:     d.startedAt,
		NetworkId:     d.networkId,
		Account:       account,
		Login:         login,
		Bootstrapping: d.bootstrapping(),
		CRDTVersion:   d.crdtVersion(),
	})
}

// crdtVersion reports the booted SDK's account CRDT-version state;
// nil when unauthorized.
func (d *deps) crdtVersion() *api.CRDTVersionState {
	h := d.enterGate()
	if h == nil {
		return nil
	}
	defer d.gate.leave(h)
	if d.sdk == nil {
		return nil
	}
	st := d.sdk.CRDTVersion()
	return &api.CRDTVersionState{Supported: st.Supported, Stored: st.Stored, Newer: st.Newer}
}

// shutdownHandler handles POST /v1/shutdown. Lifetime belongs to the
// server's owner: a managed host stops it here with the control token;
// a standalone server is the user's, stopped with `any stop` or a
// signal, and refuses. Stays outside the auth guard so an unauthorized
// managed server is still stoppable.
//
//	@Summary	Graceful shutdown (managed servers; needs the control token)
//	@Tags		system
//	@Param		X-Any-Control-Token	header	string	false	"managed servers: the control token"
//	@Success	204
//	@Failure	403	{object}	api.ErrorEnvelope
//	@Router		/shutdown [post]
func (d *deps) shutdownHandler(c echo.Context) error {
	if !d.cfg.Managed() {
		return writeError(c, http.StatusForbidden, "shutdown.not_managed",
			"standalone server: stop it with `any stop` or a signal", nil)
	}
	select {
	case d.shutdown <- struct{}{}:
	default:
	}
	return c.NoContent(http.StatusNoContent)
}

// runOnOpenedLogin runs fn inside the gate when w is a waiting login
// that has since opened as the currently live engine. Reports false
// when w was cancelled, torn down, or replaced by another engine.
func (d *deps) runOnOpenedLogin(c echo.Context, w *loginWait, fn func() error) (ran bool, err error) {
	if w == nil || !w.opened.Load() || w.eng.done.Load() {
		return false, nil
	}
	h := d.enterGate()
	if h == nil {
		return false, nil
	}
	defer d.gate.leave(h)
	if d.sdk != w.sdk || w.eng.done.Load() {
		return false, nil
	}
	if engCtx := d.shutdownCtx; engCtx != nil {
		ctx, cancel := context.WithCancel(c.Request().Context())
		stop := context.AfterFunc(engCtx, cancel)
		defer stop()
		defer cancel()
		c.SetRequest(c.Request().WithContext(ctx))
	}
	return true, fn()
}

const manualGrantRefreshMinInterval = time.Minute

var monoEpoch = time.Now()

func monoNano() int64 {
	return max(int64(time.Since(monoEpoch)), 1)
}
