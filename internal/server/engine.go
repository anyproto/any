package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anyproto/any-sync/app/logger"
	"go.uber.org/zap"

	anysyncsdk "github.com/anyproto/any-sync-sdk"
	"github.com/anyproto/any-sync-sdk/pairing"
	"github.com/anyproto/any-sync-sdk/space"
	"github.com/anyproto/any-sync/util/crypto"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/config"
	"github.com/anyproto/any/internal/index"
	"github.com/anyproto/any/internal/indexer"
	"github.com/anyproto/any/internal/localstore"
	"github.com/anyproto/any/internal/push"
	"github.com/anyproto/any/internal/version"
)

// engine bundles everything that exists only while an account is
// booted: the per-account instance lock, the SDK, the indexer, the push
// service, and every goroutine and stream working against them. One at
// a time per process; built by server.Run (an identity resolved at
// boot) or by POST /v1/auth, torn down by shutdown, DELETE /v1/auth or
// an account switch — the listener outlives it.
type engine struct {
	lock    *Lock
	sdk     *anysyncsdk.SDK
	indexer *indexer.Indexer
	push    *push.Service
	// local is the local store over the SDK's own DB (handlers_local.go);
	// nil when local.enabled is false. No lifecycle of its own — the
	// SDK opens and closes the file.
	local *localstore.Store
	// keys holds the account's keys (keys.go), in the SDK's own DB too.
	keys    *keyStore
	account string
	// signKey is the account key, kept to sign requests the server makes
	// on the account's behalf (POST /v1/account/access-code).
	signKey crypto.PrivKey
	// dir is the account dir the lock, pid and addr files live in.
	dir string
	// walletPath is the wallet file path when booted in standalone mode.
	walletPath string
	// initialDeviceName is the sanitized pairing/login device name to persist
	// into login.json once the engine is published.
	initialDeviceName string
	// cleanupBoot removes only files or directories freshly created by this
	// boot attempt if boot is aborted before publish.
	cleanupBoot            func()
	cleanupBootPostRelease func()
	// derived is the derived-space registry resolved against this
	// account (see derivedspaces.go).
	derived []resolvedDerivedSpace
	// chunkers is the index chunker registry driven by this engine's
	// indexer. Per engine: the schema chunker keeps per-space catalog
	// state that must not carry over to the next account.
	chunkers *index.Registry
	// loginPending marks a login that has not seen the account's first
	// sync (loginstate.go): the engine is published closed and opens
	// once the tech space has synced.
	loginPending bool
	// startWork starts what works on the account's data: the device
	// registry refresh, the indexer and push. Run once, when the engine
	// opens — never against a tech space a login has not synced yet.
	startWork func()

	// ctx bounds every goroutine and SSE stream that belongs to this
	// engine; cancelling it is the first step of teardown. Streams
	// select on it and emit their terminal frame with closeReason.
	ctx    context.Context
	cancel context.CancelFunc
	// wg tracks the engine's own goroutines (registerDevice, the push
	// kick, the standing process interest, a login's wait for its
	// first sync, bundle loser retries) so teardown can join them
	// before closing the SDK they read.
	wg sync.WaitGroup

	mu sync.Mutex
	// closeReason is the `closed{reason}` streams emit once ctx is
	// cancelled: server_shutdown for process exit, deauthorized for an
	// in-place logout or switch. Written before cancel.
	closeReason string
	// procRelease drops the standing account-scope pub/sub interest
	// for process.* broadcasts (acquired by holdProcessInterest).
	procRelease func()
	// done flips as the first step of a teardown, and again once the
	// resources are closed: late indexer frames from a torn-down engine
	// are dropped past it, and a waiting login never opens past it.
	done atomic.Bool
}

// newEngine allocates an engine with its lifecycle context; the
// resources are filled in by bootEngine.
func newEngine() *engine {
	ctx, cancel := context.WithCancel(context.Background())
	return &engine{ctx: ctx, cancel: cancel, closeReason: api.SubscribeClosedServerShutdown}
}

// spawn runs fn as one of the engine's goroutines, bounded by its ctx
// and joined at teardown.
func (e *engine) spawn(fn func(ctx context.Context)) {
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		fn(e.ctx)
	}()
}

func (e *engine) setCloseReason(reason string) {
	e.mu.Lock()
	e.closeReason = reason
	e.mu.Unlock()
}

func (e *engine) getCloseReason() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.closeReason
}

// closeResources releases everything the engine holds, in dependency
// order: cancel first so goroutines and streams unwind, join the
// goroutines, then indexer and push (their workers read the SDK), the
// SDK, and finally the instance lock. Nil-tolerant for a partially
// built engine (boot failure, hand-built test fixtures).
func (e *engine) closeResources(lg logger.CtxLogger) {
	steps := e.closeResourcesKeepLock(lg)
	steps.step("instance lock", e.lock.Release())
	steps.done(nil)
}

// abortBoot releases all engine resources, cleans up freshly created boot
// artifacts while still holding the instance lock, drops the lock, and removes
// any Windows orphan lock dir once the open handle is closed.
func (e *engine) abortBoot(lg logger.CtxLogger) {
	steps := e.closeResourcesKeepLock(lg)
	if e.cleanupBoot != nil {
		e.cleanupBoot()
	}
	steps.step("instance lock", e.lock.Release())
	if e.cleanupBootPostRelease != nil {
		e.cleanupBootPostRelease()
	}
	steps.done(nil)
}

func (e *engine) closeResourcesKeepLock(lg logger.CtxLogger) *stepLog {
	steps := newStepLog(lg, "engine close")
	e.cancel()
	var waitErr error
	if !waitWG(&e.wg, gracefulShutdownDeadline) {
		waitErr = errGoroutinesTimeout
	}
	steps.step("goroutines", waitErr)
	e.mu.Lock()
	release := e.procRelease
	e.procRelease = nil
	e.mu.Unlock()
	if release != nil {
		release()
		steps.step("processes", nil)
	}
	if e.indexer != nil {
		steps.step("indexer", e.indexer.Close())
	}
	if e.push != nil {
		steps.step("push", e.push.Close())
	}
	if e.sdk != nil {
		steps.step("sdk", e.sdk.Close())
	}
	e.done.Store(true)
	return steps
}

var errGoroutinesTimeout = errors.New("engine goroutines did not finish in time")

// waitWG waits for the group with a deadline; false on timeout.
func waitWG(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	return waitClosed(done, d)
}

// Boot verdicts decided under authMu — the authoritative ones, since
// the handler's pre-check reads the account outside the lock:
// errAlreadyAuthorized means the engine already serves the requested
// account, errAccountMismatch that it serves another one.
var (
	errAlreadyAuthorized = errors.New("already authorized")
	errAccountMismatch   = errors.New("another account is running")
	errAccountHeld       = errors.New("account resources still held by its previous session")
	// errLoginNotDiscardable means the waiting login's account dir may
	// hold more than the login made, so discardLogin leaves it.
	errLoginNotDiscardable = errors.New("login cannot be discarded")
)

// walletSeed carries inputs for creating or upgrading a wallet: either a
// BIP-39 mnemonic with its derivation index, or a 32-byte Ed25519 accountSeed.
// Zero values open an existing wallet as-is.
type walletSeed struct {
	accountSeed []byte
	mnemonic    string
	index       uint32
}

// processHook builds the indexer's process-update sink for an engine;
// nil disables process reporting (tests).
type processHook func(*engine) func(indexer.ProcessUpdate)

// linksHook builds the engine's link-index liveness publisher —
// nil = no bus event.
type linksHook func(*engine) func(spaceId string, targets []string)

// bootEngine opens the identity's keys through open and brings up the
// SDK and the indexer for it, refusing a network the account dir is
// pinned against (networkpin.go). On any failure everything already
// opened is torn back down; if THIS call freshly created the account
// dir, the orphan is removed too — otherwise a half-initialized
// account (especially a generated one whose phrase was never surfaced
// to the caller) would linger and be auto-selected on the next start.
// A pre-existing dir (an account reached under the other custody, or
// one holding data from an earlier boot) is left untouched.
// sdkHook observes the SDK as soon as it opens, before the rest of the
// boot; nil to skip.
type sdkHook func(*anysyncsdk.SDK)

// bootArtifacts records which paths in an account directory existed before a
// boot attempt so cleanup removes only files created by this attempt.
type bootArtifacts struct {
	dir               string
	walletPath        string
	deviceKeyPath     string
	loginStatePath    string
	networkPinPath    string
	sdkDir            string
	indexDir          string
	removeDir         bool
	walletExisted     bool
	deviceKeyExisted  bool
	loginStateExisted bool
	networkPinExisted bool
	sdkDirExisted     bool
	indexDirExisted   bool
}

func (a bootArtifacts) cleanup() {
	if !a.walletExisted && a.walletPath != "" {
		_ = os.Remove(a.walletPath)
	}
	if !a.deviceKeyExisted {
		_ = os.Remove(a.deviceKeyPath)
	}
	if !a.loginStateExisted {
		_ = os.Remove(a.loginStatePath)
	}
	if !a.networkPinExisted {
		_ = os.Remove(a.networkPinPath)
	}
	if !a.sdkDirExisted {
		_ = os.RemoveAll(a.sdkDir)
	}
	if !a.indexDirExisted {
		_ = os.RemoveAll(a.indexDir)
	}
	if a.removeDir {
		removeLockArtifactsBeforeRelease(a.dir)
	}
}

// cleanupPostRelease finishes orphan dir removal on Windows after server.lock
// closes; an open winner lock fails os.Remove without disturbing server.pid.
func (a bootArtifacts) cleanupPostRelease() {
	if a.removeDir && runtime.GOOS == "windows" {
		removeDirAfterReleaseWindows(a.dir)
	}
}

func snapshotBootArtifacts(dir, root, walletPath string, dirExisted bool) bootArtifacts {
	if walletPath == "" {
		walletPath = config.WalletPath(config.Config{}, dir)
	}
	removeDir := !dirExisted && dir != root && dirContainsOnlyLockFiles(dir)
	indexDir := filepath.Join(dir, "index")
	return bootArtifacts{
		dir:               dir,
		walletPath:        walletPath,
		deviceKeyPath:     deviceKeyPath(dir),
		loginStatePath:    loginStatePath(dir),
		networkPinPath:    networkPinPath(dir),
		sdkDir:            sdkDataDir(dir),
		indexDir:          indexDir,
		removeDir:         removeDir,
		walletExisted:     pathEntryExists(walletPath),
		deviceKeyExisted:  pathEntryExists(deviceKeyPath(dir)),
		loginStateExisted: pathEntryExists(loginStatePath(dir)),
		networkPinExisted: pathEntryExists(networkPinPath(dir)),
		sdkDirExisted:     pathEntryExists(sdkDataDir(dir)),
		indexDirExisted:   pathEntryExists(indexDir),
	}
}

// pathEntryExists uses Lstat so broken symlinks (e.g. unmounted volumes) and
// permission-denied paths count as pre-existing and are never deleted.
func pathEntryExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil || !errors.Is(err, os.ErrNotExist)
}

func dirContainsOnlyLockFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		name := e.Name()
		if name != "server.lock" && name != "server.pid" {
			return false
		}
	}
	return true
}

func dirContainsOnlyLockFile(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.Name() != "server.lock" {
			return false
		}
	}
	return true
}

func removeLockArtifactsBeforeRelease(dir string) {
	if !dirContainsOnlyLockFiles(dir) {
		return
	}
	_ = os.Remove(config.PIDPath(dir))
	if runtime.GOOS != "windows" {
		_ = os.Remove(config.LockPath(dir))
		_ = os.Remove(dir)
	}
}

func removeDirAfterReleaseWindows(dir string) {
	if !dirContainsOnlyLockFile(dir) {
		return
	}
	if err := os.Remove(config.LockPath(dir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}
	_ = os.Remove(dir)
}

// bootCommitHooks coordinate pre- and post-publish callbacks under authMu.
type bootCommitHooks struct {
	prePublish  func(*engine) error
	postPublish func(*engine)
}

func bootEngine(ctx context.Context, cfg config.Config, root string, id *Identity, open credential, onProcess processHook, onLinks linksHook, onSDK sdkHook) (_ *engine, err error) {
	steps := newStepLog(engineLog, "engine boot")
	// Runs last, after a failed boot's cleanup.
	defer func() { steps.done(err) }()
	// One read of the nodeconf feeds both the pin and the SDK, so the
	// pinned network is the one the SDK joins.
	nodeconf, networkId, err := configuredNetwork(cfg.Network)
	if err != nil {
		return nil, err
	}
	// Refused before the dir, the lock or the keys are touched.
	if _, err := checkNetworkPin(id.Dir, networkId); err != nil {
		return nil, err
	}

	dirExisted := pathEntryExists(id.Dir)
	if err := os.MkdirAll(id.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("create account dir %s: %w", id.Dir, err)
	}
	// A held lock means another process owns this account dir — bail
	// before touching the keys, and never clean up on this path. Goes
	// through acquirePIDLock so the mobile build (one in-process instance)
	// can no-op it at both bootAccount sites; see pidlock_acquire*.go.
	lock, err := acquirePIDLock(id.Dir)
	if err != nil {
		return nil, err
	}
	// Re-read under the lock: authoritative against a concurrent first
	// boot of the same account. Never RemoveAll here — a pin that appeared
	// after stat belongs to another process.
	pinned, err := checkNetworkPin(id.Dir, networkId)
	if err != nil {
		canRemove := !dirExisted && id.Dir != root
		if canRemove {
			removeLockArtifactsBeforeRelease(id.Dir)
		}
		_ = lock.Release()
		if canRemove && runtime.GOOS == "windows" {
			removeDirAfterReleaseWindows(id.Dir)
		}
		return nil, err
	}
	steps.step("lock", nil)

	artifacts := snapshotBootArtifacts(id.Dir, root, id.WalletPath, dirExisted)
	provider, _, err := open(ctx)
	if err != nil {
		artifacts.cleanup()
		_ = lock.Release()
		artifacts.cleanupPostRelease()
		return nil, err
	}

	eng := newEngine()
	eng.lock = lock
	eng.dir = id.Dir
	eng.walletPath = id.WalletPath
	eng.initialDeviceName = sanitizePlainText(id.DeviceName, pairing.MaxNameRunes)
	eng.cleanupBoot = artifacts.cleanup
	eng.cleanupBootPostRelease = artifacts.cleanupPostRelease
	eng.chunkers = NewIndexRegistry()
	eng.loginPending = loginPending(id.Dir)
	// Everything opened from here belongs to the engine: on failure
	// abortBoot closes resources, removes only artifacts created by this
	// attempt while still holding the lock, and then releases the lock.
	defer func() {
		if err != nil {
			eng.abortBoot(engineLog)
		}
	}()

	signKey, err := accountKey(ctx, provider)
	if err != nil {
		return nil, fmt.Errorf("derive account id: %w", err)
	}
	account := signKey.GetPublic().Account()
	if id.Account != "" && id.Account != account {
		return nil, fmt.Errorf("keys under %s are account %s, not %s", id.Dir, account, id.Account)
	}
	eng.account = account
	eng.signKey = signKey
	steps.step("keys", nil)

	sdk, err := OpenSDK(ctx, cfg, nodeconf, id.Dir, provider)
	if err != nil {
		return nil, fmt.Errorf("open sdk: %w", err)
	}
	eng.sdk = sdk
	steps.step("sdk", nil)
	if onSDK != nil {
		onSDK(sdk)
	}
	// A dir without a pin (new, or from before pins) adopts this network.
	// The pin guards later boots, so failing to write it never fails this
	// one.
	if !pinned {
		if err := writeNetworkPin(id.Dir, networkId); err != nil {
			engineLog.Warn("network pin not written", zap.Error(err))
		} else {
			engineLog.Info("account pinned to network", zap.String("networkId", networkId))
		}
	}
	steps.step("sdk setup", nil)

	if cfg.Index.Enabled {
		var hook func(indexer.ProcessUpdate)
		if onProcess != nil {
			hook = onProcess(eng)
		}
		var links func(string, []string)
		if onLinks != nil {
			links = onLinks(eng)
		}
		ix, err := OpenIndexer(ctx, cfg.Index, id.Dir, config.ModelsDir(root), sdk, eng.chunkers, hook, links)
		if err != nil {
			return nil, fmt.Errorf("open indexer: %w", err)
		}
		eng.indexer = ix
		steps.step("indexer", nil)
	}

	// Local store: device-local, non-CRDT collections in the SDK's
	// sdk.db under the "l_" tag. Borrows the SDK's handle — nothing to
	// open, nothing to close.
	if cfg.Local.Enabled {
		eng.local = localstore.New(sdk.Store())
	}

	if eng.keys, err = openKeys(ctx, sdk.Store(), eng.ctx, sdk.TechSpaceId()); err != nil {
		return nil, fmt.Errorf("open keys: %w", err)
	}

	derived, err := resolveDerivedSpaces(ctx, sdk)
	if err != nil {
		return nil, fmt.Errorf("resolve derived spaces: %w", err)
	}
	eng.derived = derived
	steps.step("derived spaces", nil)

	eng.startWork = func() {
		// Refresh this device's registry row: os/version are
		// server-stamped so every boot keeps them current; the display
		// name is seeded from the hostname only while the row carries
		// none so a user-set name is never clobbered. Best-effort — the
		// registry is convenience metadata and must never block boot —
		// and deferred until the SDK's bootstrap pass completes (see
		// registerDevice).
		eng.spawn(func(ctx context.Context) {
			name := eng.initialDeviceName
			if name == "" {
				name = recordedLoginDeviceName(id.Dir)
			}
			registerDevice(ctx, sdk, id.Dir, name)
		})
		eng.spawn(func(ctx context.Context) { watchDerivedSpaces(ctx, sdk, derived) })
		eng.spawn(eng.keys.keepLastUsed)

		if eng.indexer != nil {
			eng.indexer.Start(eng.ctx)
		}

		// Push notifications: only when config names a push node (the
		// SDK side was threaded by OpenSDK under the same gate). Token
		// file lives in the per-account dir; Start never fails — a
		// persisted token re-registers in the background.
		if cfg.Push.Active() {
			ps := push.New(sdk, id.Dir)
			eng.push = ps
			ps.Start(eng.ctx)
			// The first subscription sync can run before the SDK's
			// background boot pass materializes offline-created chats;
			// kick a re-sync once the pass completes so healing doesn't
			// wait for the periodic tick. sdk.Close also closes
			// BootstrapDone, so re-check the ctx after waking: a
			// teardown must not kick a closing service.
			eng.spawn(func(ctx context.Context) {
				select {
				case <-sdk.BootstrapDone():
					if ctx.Err() == nil {
						ps.Kick()
					}
				case <-ctx.Done():
				}
			})
		}
	}
	return eng, nil
}

// engineLog covers engine lifecycle noise that has no request context.
var engineLog = logger.NewNamed("engine")

// stepLog logs the steps of an engine boot or close, each with its
// duration.
type stepLog struct {
	start time.Time
	last  time.Time
	msg   string
	lg    logger.CtxLogger
}

func newStepLog(lg logger.CtxLogger, msg string) *stepLog {
	now := time.Now()
	return &stepLog{start: now, last: now, msg: msg, lg: lg}
}

// step logs the step that ran since the previous one: Info, or Warn
// with err when it failed.
func (s *stepLog) step(name string, err error) {
	now := time.Now()
	s.log(name, now.Sub(s.last), err)
	s.last = now
}

// done logs the total, with err when the phase failed.
func (s *stepLog) done(err error) { s.log("done", time.Since(s.start), err) }

func (s *stepLog) log(name string, d time.Duration, err error) {
	fields := []zap.Field{zap.String("step", name), zap.Duration("dur", d)}
	if err != nil {
		s.lg.Warn(s.msg, append(fields, zap.Error(err))...)
		return
	}
	s.lg.Info(s.msg, fields...)
}

// registerDevice upserts THIS device's row in the account's tech-space
// devices registry (docs/23-devices.md): os and version are stamped
// fresh on every boot, the display name is seeded from the hostname
// only while the row has no name (PUT /v1/devices/me owns it
// afterwards). It waits for the SDK's bootstrap pass first: before
// offline catch-up an empty local projection is indistinguishable from
// a truly unregistered device, and seeding the hostname then would
// clobber a user-set name account-wide once the synced row merges.
// Failures are logged, never fatal.
func registerDevice(ctx context.Context, sdk *anysyncsdk.SDK, dir, initialName string) {
	select {
	case <-sdk.BootstrapDone():
	case <-ctx.Done():
		return
	}
	if ctx.Err() != nil {
		return
	}
	up := space.DeviceUpsert{OS: runtime.GOOS, Version: version.Version}
	devices, err := sdk.Spaces().ListDevices(ctx)
	if err != nil {
		// Unavailability is not an empty registry: absence can't be
		// inferred, so skip the name seed and stamp os/version only.
		engineLog.Warn("device registry read failed", zap.Error(err))
	} else {
		self := sdk.PeerId()
		named := false
		for _, dev := range devices {
			if dev.PeerId == self {
				named = dev.Name != ""
				break
			}
		}
		if !named {
			if initialName != "" {
				up.Name = initialName
			} else if host, err := os.Hostname(); err == nil {
				up.Name = host
			}
		}
	}
	if err := sdk.Spaces().SetDevice(ctx, up); err != nil {
		engineLog.Warn("device registry upsert failed", zap.Error(err))
		return
	}
	if dir != "" {
		clearLoginDeviceName(dir)
	}
}

// bootAccount boots an engine and publishes it on d. Serialized by
// authMu; at most one engine live at a time.
func (d *deps) bootAccount(id *Identity, open credential) (*engine, error) {
	return d.bootAccountWithCommit(d.runCtx, id, open, bootCommitHooks{})
}

// bootAccountWithCommit boots an engine under ctx and invokes hooks around
// publishing under authMu; aborting removes only freshly created artifacts.
func (d *deps) bootAccountWithCommit(ctx context.Context, id *Identity, open credential, hooks bootCommitHooks) (*engine, error) {
	d.authMu.Lock()
	defer d.authMu.Unlock()
	return d.bootAccountLockedWithCommit(ctx, id, open, hooks)
}

// bootAccountLocked is bootAccount with authMu held by the caller.
func (d *deps) bootAccountLocked(id *Identity, open credential) (*engine, error) {
	return d.bootAccountLockedWithCommit(d.runCtx, id, open, bootCommitHooks{})
}

func (d *deps) bootAccountLockedWithCommit(ctx context.Context, id *Identity, open credential, hooks bootCommitHooks) (*engine, error) {
	if d.shuttingDown {
		return nil, errServerShuttingDown
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if d.eng != nil {
		if id.Account != "" && d.eng.account == id.Account {
			return d.eng, errAlreadyAuthorized
		}
		return nil, errAccountMismatch
	}
	if dirHeld(id.Dir) {
		return nil, errAccountHeld
	}
	if ctx == nil {
		ctx = d.runCtx
	}
	defer d.bootingSDK.Store(nil)
	eng, err := bootEngine(ctx, d.bootConfig(), d.root, id, open, d.indexerProcessFor, d.indexerLinksFor, d.noteBootingSDK)
	if err != nil {
		// the failed boot may have removed artifacts it created
		d.authWatch.bump()
		return nil, err
	}
	if ctx.Err() != nil {
		eng.abortBoot(engineLog)
		d.authWatch.bump()
		return nil, ctx.Err()
	}
	if hooks.prePublish != nil {
		if err := hooks.prePublish(eng); err != nil {
			eng.abortBoot(engineLog)
			d.authWatch.bump()
			return nil, err
		}
	}
	d.publishEngine(eng)
	if hooks.postPublish != nil {
		hooks.postPublish(eng)
	}
	return eng, nil
}

// noteBootingSDK exposes a booting engine's SDK to host-level switches
// and applies any state already recorded to it.
func (d *deps) noteBootingSDK(sdk *anysyncsdk.SDK) {
	d.bootingSDK.Store(sdk)
	d.applyLocalDiscovery()
	d.applyDeviceState()
}

// bootConfig is the config the next engine boots with: the process
// config, with the host's local-discovery statement (PUT
// /v1/local-discovery) outranking the config default. A statement
// made after this snapshot reaches the engine through bootingSDK once
// its SDK is open.
func (d *deps) bootConfig() config.Config {
	cfg := d.cfg
	if enabled := d.localDiscovery.Load(); enabled != nil {
		cfg.P2P.LocalDiscovery = enabled
	}
	return cfg
}

// switchAccount replaces the live engine with one for id under a single
// authMu hold: teardown (streams end with deauthorized) then boot. A
// same-account race — the target already came up meanwhile — reports
// errAlreadyAuthorized with that engine, like bootAccountLocked. A
// boot failure after the teardown leaves the server unauthorized; the
// caller reports the boot error and clients re-read GET /v1/auth.
func (d *deps) switchAccount(id *Identity, open credential) (*engine, error) {
	d.authMu.Lock()
	defer d.authMu.Unlock()
	if d.shuttingDown {
		return nil, errServerShuttingDown
	}
	if d.eng != nil && d.eng.account != id.Account {
		// A target pinned to another network is refused while the
		// running account is still up.
		if err := checkConfiguredNetwork(d.cfg.Network, id.Dir); err != nil {
			return nil, err
		}
		engineLog.Info("switching account", zap.String("to", id.Account))
		d.teardownEngineLocked(engineLog, api.SubscribeClosedDeauthorized)
	}
	eng, err := d.bootAccountLocked(id, open)
	if err != nil && !errors.Is(err, errAlreadyAuthorized) {
		engineLog.Error("account switch: boot failed — server is unauthorized", zap.Error(err))
	}
	return eng, err
}

// publishEngine installs a booted engine on d and opens it — at once,
// or for a login that has not seen the account's first sync, once that
// sync has happened (awaitLogin). The field stores happen before ready
// flips; the guard's atomic load is the acquire edge that makes them
// visible to handlers.
func (d *deps) publishEngine(eng *engine) {
	d.eng = eng
	d.sdk = eng.sdk
	d.indexer = eng.indexer
	d.local = eng.local
	d.account = eng.account
	d.accountDir = eng.dir
	d.signKey = eng.signKey
	d.derived = eng.derived
	d.shutdownCtx = eng.ctx
	d.lastManualGrantRefresh.Store(0)
	d.gate.reset()
	if eng.lock != nil {
		d.recordAddrIn(eng.dir)
	}
	if eng.initialDeviceName != "" {
		_ = saveLoginDeviceName(eng.dir, eng.initialDeviceName)
	}
	if eng.walletPath != "" {
		d.deleteTornWallet(eng.walletPath)
	}
	resumePendingAccessRedeem(eng, time.Now())
	if !eng.loginPending {
		d.openEngine(eng)
		return
	}
	engineLog.Info("login waits for the account's first sync", zap.String("account", eng.account))
	d.login.Store(newLoginWait(eng))
	d.authWatch.bump()
	// As in openEngine: host-level statements that landed while this
	// engine booted are applied now that the wait is published.
	d.applyLocalDiscovery()
	d.applyDeviceState()
	eng.spawn(func(ctx context.Context) { d.awaitLogin(ctx, eng) })
}

// openEngine starts the engine's account work and opens the gate. Runs
// under authMu for a boot that opens at once, and on an engine goroutine
// for a login whose first sync has just happened — openMu keeps that one
// from opening an engine a teardown has already begun to close.
func (d *deps) openEngine(eng *engine) {
	d.openMu.Lock()
	if eng.done.Load() {
		d.openMu.Unlock()
		return
	}
	if eng.startWork != nil {
		eng.startWork()
		eng.startWork = nil
	}
	d.push = eng.push
	d.keys.Store(eng.keys)
	if eng.sdk != nil {
		// Before the first event stream: no delete goes unseen.
		d.eventsNet().followSpaces(eng)
	}
	if w := d.login.Load(); w != nil && w.eng == eng {
		w.opened.Store(true)
	}
	// ready before the wait is cleared: a request never finds neither.
	d.ready.Store(true)
	d.login.Store(nil)
	d.authWatch.bump()
	eng.spawn(func(context.Context) { d.holdProcessInterest(eng) })
	if eng.sdk != nil {
		// Ends with the SDK; frames past the teardown are dropped.
		eng.sdk.Account().SubscribeDeletion(d.accountDeletionFor(eng))
	}
	d.openMu.Unlock()
	// A statement that landed during the boot reached the booting
	// engine through bootingSDK; one that lands between that pointer
	// being cleared and ready flipping is applied now, after ready.
	d.applyLocalDiscovery()
	d.applyDeviceState()
}

// awaitLogin holds a login closed until the account's tech space has
// synced once from a sync node or a direct peer, records that in the
// account dir, and opens the engine. A login cut off before that — the
// engine torn down, the process killed — waits again on its next boot.
// An engine goroutine: it must not take authMu.
func (d *deps) awaitLogin(ctx context.Context, eng *engine) {
	sampled := make(chan struct{})
	sampleCtx, stopSampling := context.WithCancel(ctx)
	go func() {
		defer close(sampled)
		d.sampleLogin(sampleCtx, eng)
	}()
	wait := d.firstSync
	if wait == nil {
		wait = func(ctx context.Context, sdk *anysyncsdk.SDK) error { return sdk.Spaces().WaitListSynced(ctx) }
	}
	err := wait(ctx, eng.sdk)
	stopSampling()
	<-sampled
	if err != nil {
		return
	}
	// The account opens only once its state reads complete: a dir that
	// reads pending is one that never opened, which discardLogin relies on.
	for {
		err := writeLoginState(eng.dir, loginStateComplete)
		if err == nil {
			break
		}
		engineLog.Warn("login state not written — the account stays closed until it is", zap.Error(err))
		select {
		case <-ctx.Done():
			return
		case <-time.After(loginStateRetryInterval):
		}
	}
	engineLog.Info("login complete: the account's tech space has synced", zap.String("account", eng.account))
	d.openEngine(eng)
}

// loginStateRetryInterval is how often a login whose first sync has
// happened retries the write of its state.
const loginStateRetryInterval = time.Second

// deviceRegistryReadTimeout bounds deviceRegistered's local read.
const deviceRegistryReadTimeout = 5 * time.Second

// deviceRegistered reports whether the account's device registry holds
// this device's row. registerDevice writes it when an account opens, so
// a waiting login that has one was opened here by a server that kept no
// login state.
func deviceRegistered(eng *engine) (bool, error) {
	ctx, cancel := context.WithTimeout(eng.ctx, deviceRegistryReadTimeout)
	defer cancel()
	devices, err := eng.sdk.Spaces().ListDevices(ctx)
	if err != nil {
		return false, err
	}
	self := eng.sdk.PeerId()
	return slices.ContainsFunc(devices, func(dev space.Device) bool { return dev.PeerId == self }), nil
}

// discardLogin ends a login that waits for its first sync and removes
// its account dir: the keys, the data and the state the login made on
// this device. The login never opened, so the dir holds nothing the
// account's other devices lack. No-op without an engine;
// errAlreadyAuthorized for an account that is open or whose first sync
// has just been recorded, whose data is never removed.
// errLoginNotDiscardable when the dir is not the login's alone (an
// explicit wallet, data flat at the root), its login state is
// unreadable, or the device is in the account's registry or that
// registry cannot be read: such a dir may hold an account that was open.
func (d *deps) discardLogin(lg logger.CtxLogger) error {
	d.authMu.Lock()
	defer d.authMu.Unlock()
	eng := d.eng
	if eng == nil {
		return nil
	}
	if !eng.loginPending || d.ready.Load() {
		return errAlreadyAuthorized
	}
	if eng.dir != config.AccountDir(d.root, eng.account) {
		return errLoginNotDiscardable
	}
	if registered, err := deviceRegistered(eng); err != nil || registered {
		// A login that opened meanwhile has registered its device.
		if d.ready.Load() {
			return errAlreadyAuthorized
		}
		return errLoginNotDiscardable
	}
	// Decided under openMu, and done set with it: a first sync landing
	// now finds the engine closed and never opens it.
	d.openMu.Lock()
	if d.ready.Load() {
		d.openMu.Unlock()
		return errAlreadyAuthorized
	}
	switch state, _ := recordedLoginState(eng.dir); state {
	case loginStatePending:
	case loginStateComplete:
		// awaitLogin has recorded the first sync and opens next.
		d.openMu.Unlock()
		return errAlreadyAuthorized
	default:
		d.openMu.Unlock()
		return errLoginNotDiscardable
	}
	if w := d.login.Load(); w != nil && w.eng == eng {
		w.discarded.Store(true)
	}
	eng.done.Store(true)
	d.openMu.Unlock()

	lg.Info("discarding a login that waits for its first sync", zap.String("account", eng.account))
	// eng is not used past the teardown, so its memory can be collected.
	dir := eng.dir
	walletPath := eng.walletPath
	if walletPath == "" {
		walletPath = config.WalletPath(d.cfg, dir)
	}
	d.deleteTornWallet(walletPath)
	d.teardownEngineLocked(lg, api.SubscribeClosedDeauthorized)
	if dirHeld(dir) {
		return errAccountHeld
	}
	err := removeLoginDir(dir)
	// The teardown's bump woke waiters while accounts still listed the dir.
	d.authWatch.bump()
	return err
}

// loginWait is what GET /v1/auth and health report about a login that
// waits for its first sync: the account, and the tech space's sync
// state as sampleLogin last read it. Handlers on those exempt routes
// read the sample instead of the SDK, which a teardown may be closing.
type loginWait struct {
	// sdk is the waiting engine's SDK, for the local-discovery switch:
	// a direct peer is one of the two ways the wait ends.
	sdk *anysyncsdk.SDK
	// eng is the waiting engine, for the deletion revert: its call runs
	// as one of the engine's goroutines.
	eng       *engine
	sync      atomic.Pointer[api.LoginState]
	opened    atomic.Bool
	discarded atomic.Bool
}

func newLoginWait(eng *engine) *loginWait {
	w := &loginWait{sdk: eng.sdk, eng: eng}
	w.sync.Store(&api.LoginState{AccountId: eng.account, Sync: space.SyncStateUnknown.String()})
	return w
}

// sampleLogin keeps the waiting login's reported sync state current: it
// subscribes to tech-space sync-status, account deletion, and sync-grant
// changes first, then samples immediately and on every notification.
func (d *deps) sampleLogin(ctx context.Context, eng *engine) {
	w := d.login.Load()
	if w == nil {
		return
	}
	techId := eng.sdk.TechSpaceId()
	moved := make(chan struct{}, 1)
	poke := func() {
		select {
		case moved <- struct{}{}:
		default:
		}
	}
	// Subscribed before the first read: a change during or after
	// registration wakes the loop.
	unsubStatus := eng.sdk.Spaces().SubscribeStatus(func(st space.SpaceSyncStatus) {
		if st.SpaceId == techId {
			poke()
		}
	})
	defer unsubStatus()
	unsubDeletion := eng.sdk.Account().SubscribeDeletion(func(space.AccountDeletion) { poke() })
	defer unsubDeletion()
	unsubGrants := eng.sdk.Account().SubscribeGrants(func(space.GrantState) { poke() })
	defer unsubGrants()
	for {
		st := eng.sdk.Spaces().Status(techId)
		// The deletion state is read from the device: no network wait.
		deletion, _ := eng.sdk.Account().Deletion(ctx)
		next := &api.LoginState{
			AccountId:    eng.account,
			Sync:         st.State.String(),
			NetworkPeers: st.NetworkPeers,
			LocalPeers:   st.LocalPeers,
			GlobalPeers:  st.GlobalPeers,
			Deletion:     accountDeletionToAPI(deletion),
		}
		// Under openMu: a teardown sets done under it, so a closing
		// engine's sample never moves the revision past the teardown's bump.
		d.openMu.Lock()
		if !eng.done.Load() && !sameLoginState(w.sync.Load(), next) {
			w.sync.Store(next)
			d.authWatch.bump()
		}
		d.openMu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-moved:
		}
	}
}

// loginState is the waiting login as the API reports it; nil when none
// waits.
func (d *deps) loginState() *api.LoginState {
	w := d.login.Load()
	if w == nil || d.ready.Load() {
		return nil
	}
	return w.sync.Load()
}

// authState reads the account and the waiting login as one state the
// server has been in. The login is read first, so an open landing
// between the two reads reports the open account, never neither.
func (d *deps) authState() (account string, login *api.LoginState) {
	w := d.login.Load()
	if account = d.accountID(); account == "" && w != nil {
		login = w.sync.Load()
	}
	return account, login
}

// teardownEngine tears the live engine down in place and returns d to
// the unauthorized state, keeping the listener up. reason is the
// terminal `closed{reason}` every open stream receives. No-op without
// an engine.
func (d *deps) teardownEngine(lg logger.CtxLogger, reason string) {
	d.authMu.Lock()
	defer d.authMu.Unlock()
	d.teardownEngineLocked(lg, reason)
}

// teardownEngineLocked is teardownEngine with authMu held. Order:
//
//  1. ready off — the guard refuses new requests with 401 — and the
//     engine stops reporting (late indexer frames are dropped);
//  2. cancel the engine ctx — streams write their terminal frame and
//     unwind, engine goroutines return, and every gated request's
//     context is cancelled with it and its response gets a 1s write
//     deadline (routes.go), so SDK calls and writes to a stalled peer
//     return instead of holding the drain — except a sharing call past
//     its first push (invite create, guest key, direct add), which the
//     SDK runs to its end: a straggler of step 3;
//  3. drain the gate — every in-flight handler and stream leaves
//     (bounded: a handler wedged past the deadline is abandoned, and
//     the resources are released only once it leaves — never closed
//     underneath it);
//  4. detach the pub/sub interests — the next engine builds its own;
//  5. close the engine's resources (goroutines joined, indexer, push,
//     SDK, lock), THEN drop the process view and bundle observations,
//     so nothing the joined goroutines emitted survives;
//  6. clear the engine fields. The gate stays closed until the next
//     publishEngine reopens it behind the fresh fields — a request that
//     read ready=true just before step 1 is refused at the gate rather
//     than admitted against cleared fields.
//
// Nothing here takes the gate or blocks on a handler that holds it, so
// a handler must never take authMu — see the guard in routes.go.
func (d *deps) teardownEngineLocked(lg logger.CtxLogger, reason string) {
	eng := d.eng
	if eng == nil {
		return
	}
	d.openMu.Lock()
	d.ready.Store(false)
	eng.done.Store(true)
	d.login.Store(nil)
	d.openMu.Unlock()
	d.authWatch.bump()
	d.recordAddrIn("")
	eng.setCloseReason(reason)
	eng.cancel()
	d.clearPairingForEngine(eng)
	drained := d.gate.close()
	ok := waitClosed(drained, gracefulShutdownDeadline)
	d.eventsNet().detach()
	if ok {
		eng.closeResources(lg)
		d.processes().reset()
		d.bundleResolver().Reset()
		d.clearEngineFields()
	} else {
		// A straggler still executes against this engine: its fields and
		// resources (instance lock included) go once it leaves, and heldDirs
		// refuses a boot of the same account dir until then.
		lg.Error("engine teardown: in-flight requests did not finish in time; resources are released once they leave")
		d.processes().reset()
		d.bundleResolver().Reset()
		holdDir(eng.dir)
		go func() {
			<-drained
			eng.closeResources(lg)
			releaseDir(eng.dir)
			// openMu too: openEngine writes d.push under it alone.
			d.authMu.Lock()
			d.openMu.Lock()
			if d.sdk == eng.sdk {
				d.clearEngineFields()
			} else if d.push == eng.push {
				d.push = nil // publishEngine leaves push to openEngine
			}
			d.openMu.Unlock()
			d.authMu.Unlock()
			// Drop the engine first: the hook may collect its memory.
			eng = nil
			if d.engineClosed != nil {
				d.engineClosed()
			}
		}()
	}
	// Cleared unconditionally so a second teardown (server.Run's
	// deferred one) never closes the SDK twice, and spawnEngine stops
	// attaching work to a torn-down engine.
	d.eng = nil
	d.shutdownCtx = nil
	if ok && d.engineClosed != nil {
		d.engineClosed()
	}
}

// clearEngineFields drops d's references to a closed engine's parts, so
// nothing on d keeps them in memory. The caller holds authMu.
func (d *deps) clearEngineFields() {
	d.sdk = nil
	d.indexer = nil
	d.push = nil
	d.local = nil
	d.keys.Store(nil)
	d.account = ""
	d.accountDir = ""
	d.signKey = nil
	d.derived = nil
}

// holdProcessInterest acquires the standing account-scope interest for
// process.* broadcasts (ev/process/>), so this account's other
// devices' processes materialize in the view with no local SSE
// subscriber. Space-scope coverage stays subscriber-driven
// (docs/22-processes.md § Remote visibility). Retries with backoff
// until acquired or the engine goes away — unlike an SSE client, this
// interest has no reconnect path, so a one-shot attempt could silently
// cost remote visibility for the engine's lifetime.
//
// Runs as an engine goroutine and must not take authMu: teardown joins
// it while holding that lock.
func (d *deps) holdProcessInterest(eng *engine) {
	backoff := 2 * time.Second
	for {
		release, err := d.eventsNet().acquire(eng.ctx, eng.sdk, true, nil, []string{eventTopicPrefix + "process/>"})
		if err == nil {
			eng.mu.Lock()
			if eng.ctx.Err() != nil {
				eng.mu.Unlock()
				release() // engine already tearing down
				return
			}
			eng.procRelease = release
			eng.mu.Unlock()
			return
		}
		if eng.ctx.Err() != nil {
			return
		}
		handlerLog.Warn("process event interest not acquired; retrying", zap.Error(err))
		select {
		case <-eng.ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, time.Minute)
	}
}

// indexerProcessFor bridges the engine's indexer lifecycle updates onto
// the process view as device-scope processes — each device indexes its
// own copy, other devices don't care. Kinds: index.fts.<spaceId>
// (chunk/advance backlog), index.embed.<spaceId> (vector drain, total
// from the pending count), index.model_download (embedding-model
// fetch, done/total bytes, target = the file's name),
// index.links_backfill.<spaceId> (the link index rebuilt from the
// records), index.fts_upgrade.<spaceId> (the full-text index rewritten
// in place, no counters), dataset.index.<spaceId> (the SDK building a
// shared dataset's declared indexes, target = the dataset's storage
// collection). Frames are
// stamped with the engine's own account, and dropped once its
// resources are closed — a straggling download goroutine from a
// torn-down engine must not report under the next account. Cancel
// requests are ignored by these producers; work stopped mid-pass
// (space dropped, teardown) reports cancelled. Failure messages are
// deliberately generic — indexer errors carry filesystem paths and
// upstream response bodies, which never go on the wire; the detail is
// in the server log.
func (d *deps) indexerProcessFor(eng *engine) func(indexer.ProcessUpdate) {
	return func(u indexer.ProcessUpdate) {
		if eng.done.Load() {
			return
		}
		var id string
		var data processEventData
		switch u.Kind {
		case indexer.ProcessKindFTS:
			id = "index.fts." + u.SpaceId
			data = processEventData{Kind: "index.fts", Title: "Indexing for search", Target: u.SpaceId}
		case indexer.ProcessKindEmbed:
			id = processKindEmbed + "." + u.SpaceId
			data = processEventData{Kind: processKindEmbed, Title: "Embedding search index", Target: u.SpaceId}
		case indexer.ProcessKindModelDownload:
			id = "index.model_download"
			data = processEventData{Kind: "index.model_download", Title: "Downloading embedding model", Target: u.Name}
		case indexer.ProcessKindLinksBackfill:
			id = "index.links_backfill." + u.SpaceId
			data = processEventData{Kind: "index.links_backfill", Title: "Rebuilding the link index", Target: u.SpaceId}
		case indexer.ProcessKindFTSUpgrade:
			id = "index.fts_upgrade." + u.SpaceId
			data = processEventData{Kind: "index.fts_upgrade", Title: "Upgrading the full-text index", Target: u.SpaceId}
		case indexer.ProcessKindDatasetIndex:
			// One build runs per space at a time; the dataset is the
			// subject.
			id = "dataset.index." + u.SpaceId
			data = processEventData{Kind: "dataset.index", Title: "Building a dataset index", Target: u.Name}
		default:
			return
		}
		data.Done, data.Total = u.Done, u.Total
		if st := u.Embedding; st != nil {
			data.Embedding = &api.ProcessEmbedding{Phase: st.Phase, Backends: st.Backends, Reason: st.Reason}
		}
		// Non-failed messages are producer-authored status lines (e.g. the
		// download's generic "retrying" note) and safe to relay; a failed
		// frame's message is the raw error — paths and response bodies —
		// and is replaced by the generic Error below.
		data.Message = u.Message
		var typ string
		switch u.Phase {
		case indexer.ProcessStarted:
			typ = api.EventProcessStarted
		case indexer.ProcessProgress:
			typ = api.EventProcessProgress
		case indexer.ProcessDone:
			typ = api.EventProcessDone
		case indexer.ProcessCancelled:
			typ = api.EventProcessCancelled
		case indexer.ProcessFailed:
			typ = api.EventProcessFailed
			data.Message = ""
			msg := "failed; retrying — see server log"
			switch u.Kind {
			case indexer.ProcessKindDatasetIndex:
				// The SDK builds it again at the next definition
				// change or space open, not on a timer.
				msg = "failed — see server log"
			case indexer.ProcessKindModelDownload:
				// The only failed download is one that stopped: its
				// source serves another file. The next start tries again.
				msg = "stopped: the download source serves a file that fails its checksum — restart to try again; for the model's GGUF, correct index.local.modelUrl or modelSha256 first"
			case indexer.ProcessKindFTSUpgrade:
				// The next open of the space after a backoff tries
				// again; searches answer not-ready meanwhile.
				msg = "failed — see server log; tried again at the space's next open"
			}
			data.Error = &api.ProcessError{Code: data.Kind + "_failed", Message: msg}
		default:
			return
		}
		payload, err := json.Marshal(data)
		if err != nil {
			return
		}
		d.eventsHub().publish(api.Event{
			Type:   typ,
			Scope:  api.EventScopeDevice,
			Target: id,
			Data:   payload,
			Sender: &api.EventSender{Identity: eng.account, Self: true},
		})
	}
}

// indexerLinksFor bridges the link index's page signal onto the bus as
// a device-scope `links.updated` event (docs/21-events.md): the
// targets whose backlinks changed, so an open panel refreshes.
func (d *deps) indexerLinksFor(eng *engine) func(spaceId string, targets []string) {
	return func(spaceId string, targets []string) {
		if eng.done.Load() {
			return
		}
		data := api.EventLinksUpdatedData{SpaceId: spaceId, Targets: targets}
		if len(targets) > api.MaxEventLinksTargets {
			// Bounded like every bus payload; a panel showing an
			// unlisted target re-reads on Truncated.
			data.Targets, data.Truncated = targets[:api.MaxEventLinksTargets], true
		}
		payload, err := json.Marshal(data)
		if err != nil {
			return
		}
		d.eventsHub().publish(api.Event{
			Type:   api.EventLinksUpdated,
			Scope:  api.EventScopeDevice,
			Data:   payload,
			Sender: &api.EventSender{Identity: eng.account, Self: true},
		})
	}
}

// accountDeletionFor bridges a change of the account's deletion state
// onto the bus as a device-scope `account.deletion` event
// (docs/21-events.md).
func (d *deps) accountDeletionFor(eng *engine) func(space.AccountDeletion) {
	return func(st space.AccountDeletion) {
		if eng.done.Load() {
			return
		}
		payload, err := json.Marshal(accountDeletionToAPI(&st))
		if err != nil {
			return
		}
		d.eventsHub().publish(api.Event{
			Type:   api.EventAccountDeletion,
			Scope:  api.EventScopeDevice,
			Data:   payload,
			Sender: &api.EventSender{Identity: eng.account, Self: true},
		})
	}
}

// spawnEngine runs fn as a goroutine of the live engine (joined at
// teardown, bounded by its ctx). Callers hold the gate, so d.eng is
// stable; a caller that outlived a timed-out drain finds no engine and
// its work is dropped — nothing may attach to a torn-down engine.
func (d *deps) spawnEngine(fn func(ctx context.Context)) {
	if eng := d.eng; eng != nil {
		eng.spawn(fn)
	}
}
