package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"math"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/anyproto/any-sync-sdk/auth"
	"github.com/anyproto/any-sync-sdk/pairing"
	"github.com/anyproto/any-sync/app/logger"
	"go.uber.org/zap"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/config"
	"github.com/anyproto/any/internal/version"
)

const (
	pairCooldownWindow   = 10 * time.Minute
	pairCooldownStrikes  = 3
	pairCooldownDuration = 60 * time.Second
	pairRetainHistory    = 8
)

var (
	pairLog = logger.NewNamed("pairing")

	errPairNotFound       = errors.New("pairing session not found")
	errPairBusy           = errors.New("another pairing session is already active")
	errPairAlreadyAuth    = errors.New("server already runs an account")
	errServerShuttingDown = errors.New("server is shutting down")
)

type pairCooldownError struct {
	retryAfter time.Duration
}

func (e *pairCooldownError) Error() string {
	return "too many wrong verification codes; try again later"
}

func (e *pairCooldownError) retryAfterSeconds() int {
	sec := int(math.Ceil(e.retryAfter.Seconds()))
	if sec < 1 {
		return 1
	}
	return sec
}

type pairHTTPError struct {
	details map[string]any
	code    string
	message string
	status  int
}

type joinerEntry struct {
	sess       *pairing.JoinerSession
	now        func() time.Time
	id         string
	mode       pairing.Mode
	deviceName string

	bootOnce sync.Once

	mu                sync.Mutex
	claimExpiresAt    time.Time
	claimTimer        *time.Timer
	overrideErr       *api.APIError
	claimedAccount    string
	bootedAccount     string
	bootedPeer        string
	bootInFlight      bool
	localCancelled    bool
	completedFallback bool

	subsMu sync.Mutex
	subs   map[chan struct{}]struct{}
}

func (e *joinerEntry) notify() {
	e.subsMu.Lock()
	defer e.subsMu.Unlock()
	for ch := range e.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (e *joinerEntry) subscribe() (ch <-chan struct{}, unsubscribe func()) {
	c := make(chan struct{}, 1)
	e.subsMu.Lock()
	e.subs[c] = struct{}{}
	e.subsMu.Unlock()
	return c, func() {
		e.subsMu.Lock()
		delete(e.subs, c)
		e.subsMu.Unlock()
	}
}

func (e *joinerEntry) resolvedLocked() bool {
	return e.completedFallback || e.overrideErr != nil
}

func (e *joinerEntry) stopClaimTimerLocked() {
	if e.claimTimer != nil {
		e.claimTimer.Stop()
		e.claimTimer = nil
	}
}

func (e *joinerEntry) isLocallyCancelledOrResolved() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.localCancelled || e.resolvedLocked()
}

func (e *joinerEntry) beginStandaloneBoot() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.localCancelled || e.resolvedLocked() {
		return false
	}
	e.bootInFlight = true
	return true
}

func (e *joinerEntry) clearBootInFlight() {
	e.mu.Lock()
	e.bootInFlight = false
	e.mu.Unlock()
}

func (e *joinerEntry) abortStandaloneBootBeforeStart() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.localCancelled {
		return false
	}
	e.bootInFlight = false
	e.stopClaimTimerLocked()
	if !e.resolvedLocked() {
		e.overrideErr = &api.APIError{Code: "pair.rejected", Message: "pairing session was cancelled or rejected"}
	}
	return true
}

func (e *joinerEntry) finishStandaloneBoot(accountId, peerId string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stopClaimTimerLocked()
	e.bootInFlight = false
	if e.resolvedLocked() {
		return
	}
	e.bootedAccount = accountId
	e.bootedPeer = peerId
	e.completedFallback = true
}

func (e *joinerEntry) failStandaloneBoot(apiErr *api.APIError) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stopClaimTimerLocked()
	e.bootInFlight = false
	if e.resolvedLocked() {
		return
	}
	e.overrideErr = apiErr
}

func (e *joinerEntry) markClaimed(accountId string, expiresAt time.Time, onExpire func()) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.localCancelled || e.resolvedLocked() || e.claimedAccount != "" {
		return false
	}
	e.claimedAccount = accountId
	e.claimExpiresAt = expiresAt
	d := expiresAt.Sub(e.now())
	if d < time.Millisecond {
		d = time.Millisecond
	}
	e.claimTimer = time.AfterFunc(d, onExpire)
	return true
}

func (e *joinerEntry) expireClaim() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stopClaimTimerLocked()
	if e.resolvedLocked() || e.localCancelled || e.bootedPeer != "" || e.claimedAccount == "" {
		return false
	}
	e.overrideErr = &api.APIError{Code: "pair.expired", Message: "pairing session expired"}
	return true
}

func (e *joinerEntry) hasPendingClaimLocked(accountId string) bool {
	return e.claimedAccount == accountId &&
		!e.localCancelled &&
		!e.resolvedLocked() &&
		e.bootedPeer == "" &&
		e.now().Before(e.claimExpiresAt)
}

func (e *joinerEntry) hasPendingClaim(accountId string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.hasPendingClaimLocked(accountId)
}

func (e *joinerEntry) completeClaimedBoot(accountId, peerId string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.hasPendingClaimLocked(accountId) {
		return false
	}
	e.stopClaimTimerLocked()
	e.bootedAccount = accountId
	e.bootedPeer = peerId
	e.completedFallback = true
	return true
}

func (e *joinerEntry) cancelLocally() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stopClaimTimerLocked()
	e.localCancelled = true
	if !e.bootInFlight && !e.resolvedLocked() && e.bootedPeer == "" {
		e.overrideErr = &api.APIError{Code: "pair.rejected", Message: "pairing session was cancelled or rejected"}
	}
}

func (e *joinerEntry) isTerminal() bool {
	if e.sess == nil {
		e.mu.Lock()
		resolved := e.resolvedLocked()
		e.mu.Unlock()
		return resolved
	}
	st := e.snapshot(false).State
	return st == string(pairing.JoinerStateCompleted) || st == string(pairing.JoinerStateFailed)
}

func (e *joinerEntry) snapshot(includeSecrets bool) api.AuthPairSnapshot {
	snap := e.sess.Snapshot()
	now := e.now()
	e.mu.Lock()
	bootedAcc := e.bootedAccount
	bootedPeer := e.bootedPeer
	claimedAcc := e.claimedAccount
	claimExp := e.claimExpiresAt
	bootInFlight := e.bootInFlight
	localCancelled := e.localCancelled
	fallback := e.completedFallback
	overrideErr := e.overrideErr
	e.mu.Unlock()

	if claimedAcc != "" && bootedPeer == "" && !fallback && overrideErr == nil && !localCancelled && !now.Before(claimExp) {
		overrideErr = &api.APIError{Code: "pair.expired", Message: "pairing session expired"}
	}
	holdingGranted := !fallback && overrideErr == nil && !localCancelled &&
		(bootInFlight || (claimedAcc != "" && bootedPeer == "" && now.Before(claimExp)))

	out := api.AuthPairSnapshot{
		ExpiresAt: snap.ExpiresAt,
		PairingId: e.id,
		Mode:      string(e.mode),
		State:     string(snap.State),
		PeerId:    snap.PeerId,
	}
	if includeSecrets {
		out.Payload = snap.Payload
	}
	if snap.Offer != nil {
		out.Offer = &api.PairOffer{
			AccountId:   snap.Offer.AccountId,
			AccountName: snap.Offer.AccountName,
			NetworkId:   snap.Offer.NetworkId,
		}
		out.AccountId = snap.Offer.AccountId
	}
	if bootedAcc != "" {
		out.AccountId = bootedAcc
	}
	if bootedPeer != "" && out.PeerId == "" {
		out.PeerId = bootedPeer
	}

	switch {
	case fallback || snap.State == pairing.JoinerStateCompleted:
		out.State = string(pairing.JoinerStateCompleted)
		out.Error = nil
		out.Payload = ""
	case overrideErr != nil:
		cp := *overrideErr
		out.State = string(pairing.JoinerStateFailed)
		out.Error = &cp
		out.Payload = ""
	case holdingGranted:
		out.State = string(pairing.JoinerStateGranted)
		out.Error = nil
		out.Payload = ""
		if !claimExp.IsZero() {
			out.ExpiresAt = claimExp
		}
	case snap.Error != nil:
		out.Error = mapPairingSnapshotError(snap.Error)
	}
	return out
}

type holderEntry struct {
	eng  *engine
	sess *pairing.HolderSession
	id   string
	mode pairing.Mode

	subsMu sync.Mutex
	subs   map[chan struct{}]struct{}
}

func (e *holderEntry) notify() {
	e.subsMu.Lock()
	defer e.subsMu.Unlock()
	for ch := range e.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (e *holderEntry) subscribe() (ch <-chan struct{}, unsubscribe func()) {
	c := make(chan struct{}, 1)
	e.subsMu.Lock()
	e.subs[c] = struct{}{}
	e.subsMu.Unlock()
	return c, func() {
		e.subsMu.Lock()
		delete(e.subs, c)
		e.subsMu.Unlock()
	}
}

func (e *holderEntry) snapshot(includeSecrets bool) api.DevicePairSnapshot {
	snap := e.sess.Snapshot()
	out := api.DevicePairSnapshot{
		ExpiresAt: snap.ExpiresAt,
		PairingId: e.id,
		Mode:      string(e.mode),
		State:     string(snap.State),
		PeerId:    snap.PeerId,
		KeySent:   snap.KeySent,
	}
	if includeSecrets {
		out.Payload = snap.Payload
		out.Code = snap.Code
	}
	if snap.Peer != nil {
		out.Peer = &api.PairPeerInfo{
			Name:    snap.Peer.Name,
			OS:      snap.Peer.OS,
			Version: snap.Peer.Version,
		}
	}
	if snap.Error != nil {
		out.Error = mapPairingSnapshotError(snap.Error)
	}
	return out
}

// pairingManager coordinates the server's active joiner and holder pairing
// sessions, standalone post-grant auto-boot, managed /claim completion, and
// holder wrong-code cooldown.
type pairingManager struct {
	d      *deps
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// testTimeouts overrides pairing session deadlines in tests when non-zero.
	testTimeouts pairing.Timeouts
	now          func() time.Time

	mu             sync.Mutex
	stopped        bool
	activeJoiner   *joinerEntry
	joinerHistory  map[string]*joinerEntry
	joinerOrder    []string
	activeHolder   *holderEntry
	holderHistory  map[string]*holderEntry
	holderOrder    []string
	wrongCodeTimes []time.Time
	cooldownUntil  time.Time
}

// stop cancels any active joiner/holder sessions and waits for all pairing
// goroutines (including in-flight standalone boots) to finish before engine
// teardown runs.
func (pm *pairingManager) stop() {
	pm.mu.Lock()
	pm.stopped = true
	j := pm.activeJoiner
	h := pm.activeHolder
	pm.mu.Unlock()

	pm.cancel()
	if j != nil {
		j.cancelLocally()
		if j.sess != nil {
			j.sess.Cancel()
		}
	}
	if h != nil && h.sess != nil {
		h.sess.Cancel()
	}
	pm.wg.Wait()
}

func (pm *pairingManager) startJoiner(ctx context.Context, req api.AuthPairStartRequest) (*joinerEntry, error) {
	if !pm.d.cfg.P2P.PairingEnabled() {
		return nil, pairing.ErrDisabled
	}
	if !pm.d.cfg.Managed() {
		if acc, login := pm.d.authState(); acc != "" || login != nil {
			return nil, errPairAlreadyAuth
		}
	}
	mode := pairing.Mode(req.Mode)
	peerName := req.DeviceName
	if peerName == "" {
		peerName = defaultDeviceName()
	}
	networkId := pm.d.effectiveNetworkID()

	pm.mu.Lock()
	if pm.stopped {
		pm.mu.Unlock()
		return nil, errServerShuttingDown
	}
	if pm.activeJoiner != nil && !pm.activeJoiner.isTerminal() {
		pm.mu.Unlock()
		return nil, errPairBusy
	}
	id := mintPairID()
	entry := newJoinerEntry(id, mode, req.DeviceName, pm.now)
	pm.activeJoiner = entry
	pm.mu.Unlock()

	sess, err := pairing.StartJoiner(ctx, pairing.JoinerConfig{
		Mode:          mode,
		Payload:       req.Payload,
		RelayURLs:     pm.d.cfg.P2P.Global.RelayUrls,
		AllowInsecure: pm.d.cfg.P2P.Global.InsecureRelay,
		Peer: pairing.PeerInfo{
			Name:    peerName,
			OS:      runtime.GOOS,
			Version: version.Version,
		},
		NetworkId: networkId,
		CheckOffer: func(off pairing.Offer) error {
			return pm.checkOfferNetworkPin(off)
		},
		OnChange: func() {
			pm.onJoinerChange(entry)
		},
		Timeouts: pm.testTimeouts,
	})
	if err != nil {
		pm.mu.Lock()
		if pm.activeJoiner == entry {
			pm.activeJoiner = nil
		}
		pm.mu.Unlock()
		return nil, err
	}

	pm.mu.Lock()
	entry.sess = sess
	pm.rememberJoinerLocked(entry)
	pm.mu.Unlock()

	pm.onJoinerChange(entry)
	return entry, nil
}

func (pm *pairingManager) onJoinerChange(entry *joinerEntry) {
	if entry.sess == nil {
		return
	}
	snap := entry.sess.Snapshot()
	if snap.State == pairing.JoinerStateGranted && !pm.d.cfg.Managed() {
		entry.bootOnce.Do(func() {
			if entry.beginStandaloneBoot() {
				pm.startStandaloneBoot(entry)
			}
		})
	}
	entry.notify()
}

func (pm *pairingManager) startStandaloneBoot(entry *joinerEntry) {
	pm.wg.Add(1)
	go func() {
		defer pm.wg.Done()
		accountId, seed, err := entry.sess.TakeSeed()
		if err != nil {
			entry.clearBootInFlight()
			entry.notify()
			return
		}
		defer clear(seed)

		if entry.abortStandaloneBootBeforeStart() {
			_ = entry.sess.Fail(pairing.ErrRejected)
			entry.notify()
			return
		}

		_, rawKey, err := auth.AccountFromSeed(seed)
		if err != nil {
			entry.failStandaloneBoot(&api.APIError{Code: "auth.bad_account_key", Message: "invalid account key"})
			_ = entry.sess.Fail(err)
			entry.notify()
			return
		}
		defer clear(rawKey)

		identity, open, _ := pm.d.credentialForSeed(pm.ctx, accountId, seed, rawKey)
		identity.DeviceName = entry.deviceName
		open = loginCredential(identity.Dir, identity.keyPath(), open)

		eng, err := pm.d.bootAccount(identity, open)
		if err != nil && !errors.Is(err, errAlreadyAuthorized) {
			apiErr := mapStandaloneBootError(err)
			pairLog.Warn("paired standalone boot failed", zap.String("code", apiErr.Code), zap.Error(err))
			entry.failStandaloneBoot(apiErr)
			_ = entry.sess.Fail(err)
			entry.notify()
			return
		}

		peerId := eng.sdk.PeerId()
		entry.finishStandaloneBoot(accountId, peerId)
		_ = entry.sess.Complete(peerId)
		entry.notify()
	}()
}

func (pm *pairingManager) getJoiner(id string) (*joinerEntry, error) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if entry, ok := pm.joinerHistory[id]; ok && entry.sess != nil {
		return entry, nil
	}
	return nil, errPairNotFound
}

func (pm *pairingManager) claimJoiner(id string) (api.AuthPairClaimResponse, error) {
	entry, err := pm.getJoiner(id)
	if err != nil {
		return api.AuthPairClaimResponse{}, err
	}
	if entry.isLocallyCancelledOrResolved() {
		return api.AuthPairClaimResponse{}, pairing.ErrInvalidState
	}
	claimExp := entry.sess.Snapshot().ExpiresAt
	accountId, seed, err := entry.sess.TakeSeed()
	if err != nil {
		return api.AuthPairClaimResponse{}, err
	}
	defer clear(seed)

	if now := pm.now(); claimExp.IsZero() || !now.Before(claimExp) {
		ttl := pm.testTimeouts.StepTTL
		if ttl <= 0 {
			ttl = 2 * time.Minute
		}
		claimExp = now.Add(ttl)
	}
	if !entry.markClaimed(accountId, claimExp, func() {
		if entry.expireClaim() {
			entry.sess.Cancel()
			entry.notify()
		}
	}) {
		return api.AuthPairClaimResponse{}, pairing.ErrAlreadyClaimed
	}
	return api.AuthPairClaimResponse{
		AccountId:  accountId,
		AccountKey: base64.StdEncoding.EncodeToString(seed),
	}, nil
}

func (pm *pairingManager) claimedDeviceName(accountId string) string {
	pm.mu.Lock()
	entry := pm.activeJoiner
	pm.mu.Unlock()
	if entry == nil || entry.sess == nil || !entry.hasPendingClaim(accountId) {
		return ""
	}
	return entry.deviceName
}

// notifyAccountBooted completes any active managed joiner session whose claimed
// account just booted (or was already authorized). Always called outside authMu.
func (pm *pairingManager) notifyAccountBooted(accountId, peerId string) {
	if accountId == "" || peerId == "" {
		return
	}
	pm.mu.Lock()
	entry := pm.activeJoiner
	pm.mu.Unlock()
	if entry == nil || entry.sess == nil {
		return
	}
	if !entry.completeClaimedBoot(accountId, peerId) {
		return
	}
	_ = entry.sess.Complete(peerId)
	entry.notify()
}

func (pm *pairingManager) startHolder(ctx context.Context, eng *engine, req api.DevicePairStartRequest) (*holderEntry, error) {
	if eng == nil {
		return nil, errPairNotFound
	}
	if !pm.d.cfg.P2P.PairingEnabled() {
		return nil, pairing.ErrDisabled
	}
	now := pm.now()
	pm.mu.Lock()
	if pm.stopped {
		pm.mu.Unlock()
		return nil, errServerShuttingDown
	}
	if now.Before(pm.cooldownUntil) {
		rem := pm.cooldownUntil.Sub(now)
		pm.mu.Unlock()
		return nil, &pairCooldownError{retryAfter: rem}
	}
	if pm.activeHolder != nil && pm.activeHolder.eng == eng && pm.activeHolder.sess != nil && !pm.activeHolder.sess.Snapshot().State.Terminal() {
		pm.mu.Unlock()
		return nil, errPairBusy
	}
	id := mintPairID()
	mode := pairing.Mode(req.Mode)
	entry := newHolderEntry(id, mode, eng)
	pm.activeHolder = entry
	pm.mu.Unlock()

	accountName := accountDisplayName(ctx, eng)
	networkId := pm.d.effectiveNetworkID()

	sess, err := pairing.StartHolder(ctx, pairing.HolderConfig{
		Mode:          mode,
		Payload:       req.Payload,
		RelayURLs:     pm.d.cfg.P2P.Global.RelayUrls,
		AllowInsecure: pm.d.cfg.P2P.Global.InsecureRelay,
		SignKey:       eng.signKey,
		AccountId:     eng.account,
		AccountName:   accountName,
		NetworkId:     networkId,
		OnWrongCode:   pm.recordWrongCode,
		OnChange:      entry.notify,
		Timeouts:      pm.testTimeouts,
	})
	if err != nil {
		pm.mu.Lock()
		if pm.activeHolder == entry {
			pm.activeHolder = nil
		}
		pm.mu.Unlock()
		return nil, err
	}

	pm.mu.Lock()
	entry.sess = sess
	pm.rememberHolderLocked(entry)
	pm.mu.Unlock()
	return entry, nil
}

func (pm *pairingManager) getHolder(eng *engine, id string) (*holderEntry, error) {
	if eng == nil {
		return nil, errPairNotFound
	}
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if entry, ok := pm.holderHistory[id]; ok && entry.eng == eng && entry.sess != nil {
		return entry, nil
	}
	return nil, errPairNotFound
}

func (pm *pairingManager) clearHolderEngine(eng *engine) {
	if eng == nil {
		return
	}
	pm.mu.Lock()
	var active *holderEntry
	if pm.activeHolder != nil && pm.activeHolder.eng == eng {
		active = pm.activeHolder
		pm.activeHolder = nil
	}
	for id, entry := range pm.holderHistory {
		if entry.eng == eng {
			delete(pm.holderHistory, id)
		}
	}
	pm.holderOrder = slices.DeleteFunc(pm.holderOrder, func(id string) bool {
		_, ok := pm.holderHistory[id]
		return !ok
	})
	pm.mu.Unlock()

	if active != nil && active.sess != nil {
		active.sess.Cancel()
	}
}

func (pm *pairingManager) recordWrongCode() {
	now := pm.now()
	cutoff := now.Add(-pairCooldownWindow)

	pm.mu.Lock()
	defer pm.mu.Unlock()
	pm.wrongCodeTimes = slices.DeleteFunc(pm.wrongCodeTimes, func(t time.Time) bool {
		return t.Before(cutoff)
	})
	pm.wrongCodeTimes = append(pm.wrongCodeTimes, now)
	if len(pm.wrongCodeTimes) >= pairCooldownStrikes {
		pm.cooldownUntil = now.Add(pairCooldownDuration)
		pm.wrongCodeTimes = pm.wrongCodeTimes[:0]
	}
}

func (pm *pairingManager) checkOfferNetworkPin(off pairing.Offer) error {
	dir := config.AccountDir(pm.d.root, off.AccountId)
	if _, err := checkNetworkPin(dir, off.NetworkId); err != nil {
		return pairing.ErrNetworkMismatch
	}
	if config.HasRootWallet(pm.d.root) && pm.d.rootWalletID(pm.ctx) == off.AccountId {
		if _, err := checkNetworkPin(pm.d.root, off.NetworkId); err != nil {
			return pairing.ErrNetworkMismatch
		}
	}
	return nil
}

func (pm *pairingManager) rememberJoinerLocked(entry *joinerEntry) {
	pm.joinerHistory[entry.id] = entry
	pm.joinerOrder = append(pm.joinerOrder, entry.id)
	for len(pm.joinerOrder) > pairRetainHistory {
		oldest := pm.joinerOrder[0]
		if pm.activeJoiner != nil && pm.activeJoiner.id == oldest {
			break
		}
		delete(pm.joinerHistory, oldest)
		pm.joinerOrder = pm.joinerOrder[1:]
	}
}

func (pm *pairingManager) rememberHolderLocked(entry *holderEntry) {
	pm.holderHistory[entry.id] = entry
	pm.holderOrder = append(pm.holderOrder, entry.id)
	for len(pm.holderOrder) > pairRetainHistory {
		oldest := pm.holderOrder[0]
		if pm.activeHolder != nil && pm.activeHolder.id == oldest {
			break
		}
		delete(pm.holderHistory, oldest)
		pm.holderOrder = pm.holderOrder[1:]
	}
}

func (d *deps) pairingMgr() *pairingManager {
	d.pairingOnce.Do(func() {
		d.pairing.Store(newPairingManager(d))
	})
	return d.pairing.Load()
}

func (d *deps) beginShutdown() {
	d.authMu.Lock()
	d.shuttingDown = true
	d.authMu.Unlock()
}

func (d *deps) stopPairing() {
	d.pairingMgr().stop()
}

func (d *deps) clearPairingForEngine(eng *engine) {
	if pm := d.pairing.Load(); pm != nil {
		pm.clearHolderEngine(eng)
	}
}

func (d *deps) claimedPairingDeviceName(accountId string) string {
	if pm := d.pairing.Load(); pm != nil {
		return pm.claimedDeviceName(accountId)
	}
	return ""
}

func (d *deps) notifyPairingBooted(accountId, peerId string) {
	if pm := d.pairing.Load(); pm != nil {
		pm.notifyAccountBooted(accountId, peerId)
	}
}

func (d *deps) effectiveNetworkID() string {
	if d.networkId != "" {
		return d.networkId
	}
	if _, id, err := configuredNetwork(d.cfg.Network); err == nil {
		return id
	}
	return ""
}

func newJoinerEntry(id string, mode pairing.Mode, deviceName string, now func() time.Time) *joinerEntry {
	if now == nil {
		now = time.Now
	}
	return &joinerEntry{
		now:        now,
		id:         id,
		mode:       mode,
		deviceName: deviceName,
		subs:       make(map[chan struct{}]struct{}),
	}
}

func newHolderEntry(id string, mode pairing.Mode, eng *engine) *holderEntry {
	return &holderEntry{
		eng:  eng,
		id:   id,
		mode: mode,
		subs: make(map[chan struct{}]struct{}),
	}
}

func newPairingManager(d *deps) *pairingManager {
	parent := d.runCtx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	return &pairingManager{
		d:             d,
		ctx:           ctx,
		cancel:        cancel,
		now:           time.Now,
		joinerHistory: make(map[string]*joinerEntry),
		holderHistory: make(map[string]*holderEntry),
	}
}

func mintPairID() string {
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	return hex.EncodeToString(buf[:])
}

func defaultDeviceName() string {
	host, err := os.Hostname()
	if err != nil {
		return "any"
	}
	if clean := sanitizePlainText(host, pairing.MaxNameRunes); clean != "" {
		return clean
	}
	return "any"
}

func accountDisplayName(ctx context.Context, eng *engine) string {
	if eng == nil || eng.sdk == nil {
		return ""
	}
	meta, present, err := eng.sdk.Account().Metadata(ctx)
	if err != nil || !present {
		return ""
	}
	return sanitizePlainText(meta.Name, pairing.MaxAccountNameRunes)
}

func sanitizePlainText(s string, maxRunes int) string {
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= maxRunes {
			break
		}
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || unicode.Is(unicode.Cf, r) ||
			r == '\u115f' || r == '\u1160' || r == '\u3164' || r == '\uffa0' || r == '\u2800' {
			continue
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}

func mapStandaloneBootError(err error) *api.APIError {
	if errors.Is(err, errAccountMismatch) {
		return &api.APIError{
			Code:    "auth.already_authorized",
			Message: "server already runs another account",
		}
	}
	if errors.Is(err, errServerShuttingDown) {
		return &api.APIError{
			Code:    "pair.boot_failed",
			Message: "server is shutting down",
		}
	}
	m := classifyBootError(err)
	code := m.code
	if code == "internal" {
		code = "pair.boot_failed"
	}
	return &api.APIError{
		Code:    code,
		Message: m.message,
		Details: m.details,
	}
}

func mapPairingSnapshotError(err error) *api.APIError {
	switch {
	case errors.Is(err, pairing.ErrExpired):
		return &api.APIError{Code: "pair.expired", Message: "pairing session expired"}
	case errors.Is(err, pairing.ErrRejected):
		return &api.APIError{Code: "pair.rejected", Message: "pairing session was cancelled or rejected"}
	case errors.Is(err, pairing.ErrWrongCode):
		return &api.APIError{Code: "pair.wrong_code", Message: "wrong verification code"}
	case errors.Is(err, pairing.ErrBusy):
		return &api.APIError{Code: "pair.busy", Message: "peer pairing session is already claimed"}
	case errors.Is(err, pairing.ErrNetworkMismatch):
		return &api.APIError{Code: "pair.network_mismatch", Message: "offered account belongs to a different network"}
	case errors.Is(err, pairing.ErrBadOffer):
		return &api.APIError{Code: "pair.bad_offer", Message: "invalid or tampered account offer"}
	case errors.Is(err, pairing.ErrPeerDisconnected):
		return &api.APIError{Code: "pair.peer_disconnected", Message: "peer disconnected before pairing finished"}
	case errors.Is(err, pairing.ErrRelayUnreachable):
		return &api.APIError{Code: "pair.relay_unreachable", Message: "no pairing relay could be reached"}
	case errors.Is(err, pairing.ErrGrantUnconfirmed):
		return &api.APIError{Code: "pair.grant_unconfirmed", Message: "account seed was sent, but the joining device did not confirm boot"}
	default:
		return &api.APIError{Code: "pair.protocol_error", Message: "pairing protocol error"}
	}
}

func mapPairingHTTPError(err error) pairHTTPError {
	var cooldown *pairCooldownError
	switch {
	case errors.As(err, &cooldown):
		return pairHTTPError{
			status:  http.StatusTooManyRequests,
			code:    "pair.cooldown",
			message: cooldown.Error(),
			details: map[string]any{"retryAfterSeconds": cooldown.retryAfterSeconds()},
		}
	case errors.Is(err, errServerShuttingDown):
		return pairHTTPError{status: http.StatusServiceUnavailable, code: "server.shutting_down", message: "server is shutting down"}
	case errors.Is(err, errPairNotFound):
		return pairHTTPError{status: http.StatusNotFound, code: "pair.not_found", message: "unknown pairing session"}
	case errors.Is(err, errPairBusy), errors.Is(err, pairing.ErrBusy):
		return pairHTTPError{status: http.StatusConflict, code: "pair.busy", message: "another pairing session is already active in this role"}
	case errors.Is(err, errPairAlreadyAuth):
		return pairHTTPError{status: http.StatusConflict, code: "auth.already_authorized", message: "server already runs an account"}
	case errors.Is(err, pairing.ErrDisabled):
		return pairHTTPError{status: http.StatusConflict, code: "pair.disabled", message: "pairing is disabled (no relay URLs configured or P2P disabled)"}
	case errors.Is(err, pairing.ErrBadPayload):
		return pairHTTPError{status: http.StatusBadRequest, code: "pair.bad_payload", message: "invalid pairing token or unlisted relay URL"}
	case errors.Is(err, pairing.ErrWrongRole):
		return pairHTTPError{status: http.StatusBadRequest, code: "pair.wrong_role", message: "pairing token role matches this device's role"}
	case errors.Is(err, pairing.ErrBadCode):
		return pairHTTPError{status: http.StatusBadRequest, code: "pair.bad_code", message: "verification code must be 6 digits"}
	case errors.Is(err, pairing.ErrBadPeerInfo):
		return pairHTTPError{status: http.StatusBadRequest, code: "request.invalid_field", message: "invalid deviceName", details: map[string]any{"field": "deviceName"}}
	case errors.Is(err, pairing.ErrInvalidState):
		return pairHTTPError{status: http.StatusConflict, code: "pair.invalid_state", message: "action is not valid in the session's current state"}
	case errors.Is(err, pairing.ErrAlreadyClaimed):
		return pairHTTPError{status: http.StatusConflict, code: "pair.already_claimed", message: "account seed was already claimed from this session"}
	case errors.Is(err, pairing.ErrRelayUnreachable):
		return pairHTTPError{status: http.StatusServiceUnavailable, code: "pair.relay_unreachable", message: "no pairing relay could be reached"}
	case errors.Is(err, pairing.ErrPeerDisconnected):
		return pairHTTPError{status: http.StatusServiceUnavailable, code: "pair.peer_disconnected", message: "peer disconnected"}
	default:
		return pairHTTPError{status: http.StatusInternalServerError, code: "internal", message: "pairing error"}
	}
}
