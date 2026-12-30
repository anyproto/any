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
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/anyproto/any-sync-sdk/auth"
	"github.com/anyproto/any-sync-sdk/pairing"
	"github.com/anyproto/any-sync/app/logger"
	"github.com/anyproto/any-sync/util/crypto"
	"go.uber.org/zap"

	"github.com/anyproto/any/internal/api"
	"github.com/anyproto/any/internal/config"
	"github.com/anyproto/any/internal/version"
)

const (
	pairCooldownWindow     = 10 * time.Minute
	pairCooldownStrikes    = 3
	pairCooldownDuration   = 60 * time.Second
	pairRetainHistory      = 8
	pairCompleteWait       = 250 * time.Millisecond
	pairFilteredRelaysWarn = "device pairing disabled: none of the configured p2p.global.relayUrls are compatible with pairing"
)

var (
	pairLog = logger.NewNamed("pairing")

	errPairNotFound         = errors.New("pairing session not found")
	errPairBusy             = errors.New("another pairing session is already active")
	errPairAlreadyAuth      = errors.New("server already runs an account")
	errPairDisabledFiltered = errors.New("pairing disabled: all configured relays filtered")
	errServerShuttingDown   = errors.New("server is shutting down")
)

// pairCooldownError reports a temporary holder start cooldown after repeated
// wrong verification codes.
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

// pairHTTPError carries the HTTP status and API error envelope fields produced
// when mapping a pairing error onto an HTTP response.
type pairHTTPError struct {
	details map[string]any
	code    string
	message string
	status  int
}

// subsSet broadcasts state-change wakeups to SSE subscribers.
type subsSet struct {
	mu   sync.Mutex
	subs map[chan struct{}]struct{}
}

func (s *subsSet) notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (s *subsSet) subscribe() (ch <-chan struct{}, unsubscribe func()) {
	c := make(chan struct{}, 1)
	s.mu.Lock()
	s.subs[c] = struct{}{}
	s.mu.Unlock()
	return c, func() {
		s.mu.Lock()
		delete(s.subs, c)
		s.mu.Unlock()
	}
}

func newSubsSet() subsSet {
	return subsSet{subs: make(map[chan struct{}]struct{})}
}

// joinerEntry tracks one joiner pairing session, its standalone boot or
// managed /claim state, and its SSE subscribers.
type joinerEntry struct {
	sess       atomic.Pointer[pairing.JoinerSession]
	now        func() time.Time
	id         string
	mode       pairing.Mode
	deviceName string
	subs       subsSet

	mu                sync.Mutex
	cancelStart       context.CancelFunc
	bootCancel        context.CancelFunc
	claimExpiresAt    time.Time
	claimTimer        *time.Timer
	overrideErr       *api.APIError
	claimedAccount    string
	bootedAccount     string
	bootedPeer        string
	seedEverClaimed   bool
	claimInFlight     bool
	bootInFlight      bool
	publishCommitted  bool
	localCancelled    bool
	completedFallback bool
}

func (e *joinerEntry) notify() { e.subs.notify() }

func (e *joinerEntry) subscribe() (ch <-chan struct{}, unsubscribe func()) {
	return e.subs.subscribe()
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

func (e *joinerEntry) holdingGrantedLocked(now time.Time) bool {
	return !e.completedFallback && e.overrideErr == nil && !e.localCancelled &&
		(e.bootInFlight || e.claimInFlight || (e.claimedAccount != "" && e.bootedPeer == "" && now.Before(e.claimExpiresAt)))
}

func (e *joinerEntry) isBootInFlight() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.bootInFlight
}

func (e *joinerEntry) isLocallyCancelledOrResolved() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.localCancelled || e.resolvedLocked()
}

func (e *joinerEntry) clearBootInFlight() {
	e.mu.Lock()
	e.bootInFlight = false
	e.mu.Unlock()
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

func (e *joinerEntry) hasPendingClaimLocked(accountId string, now time.Time) bool {
	return e.claimedAccount == accountId &&
		!e.localCancelled &&
		!e.resolvedLocked() &&
		e.bootedPeer == "" &&
		now.Before(e.claimExpiresAt)
}

func (e *joinerEntry) hasPendingClaim(accountId string) bool {
	now := e.now()
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.hasPendingClaimLocked(accountId, now)
}

func (e *joinerEntry) completeClaimedBoot(accountId, peerId string) bool {
	now := e.now()
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.hasPendingClaimLocked(accountId, now) {
		return false
	}
	e.stopClaimTimerLocked()
	e.bootedAccount = accountId
	e.bootedPeer = peerId
	e.completedFallback = true
	return true
}

// cancel marks a non-terminal joiner session locally cancelled and aborts any
// in-flight start or standalone boot without blocking on authMu. Already-
// terminal sessions keep their recorded outcome unchanged.
func (e *joinerEntry) cancel() {
	now := e.now()
	sess := e.sess.Load()

	e.mu.Lock()
	var (
		cancelStart context.CancelFunc
		bootCancel  context.CancelFunc
		shouldAbort bool
	)
	if !e.resolvedLocked() && !e.publishCommitted {
		if sess != nil {
			snap := sess.Snapshot()
			switch {
			case snap.State == pairing.JoinerStateCompleted:
				e.completedFallback = true
			case snap.State == pairing.JoinerStateFailed && !e.holdingGrantedLocked(now):
				e.overrideErr = mapPairingSnapshotError(snap.Error)
			default:
				e.stopClaimTimerLocked()
				e.localCancelled = true
				if !e.seedEverClaimed {
					e.claimInFlight = false
					e.claimedAccount = ""
				}
				e.overrideErr = &api.APIError{Code: "pair.rejected", Message: "pairing session was cancelled or rejected"}
				cancelStart = e.cancelStart
				bootCancel = e.bootCancel
				shouldAbort = true
			}
		} else {
			e.stopClaimTimerLocked()
			e.localCancelled = true
			e.claimInFlight = false
			e.claimedAccount = ""
			e.overrideErr = &api.APIError{Code: "pair.rejected", Message: "pairing session was cancelled or rejected"}
			cancelStart = e.cancelStart
			shouldAbort = true
		}
	}
	e.mu.Unlock()

	if cancelStart != nil {
		cancelStart()
	}
	if bootCancel != nil {
		bootCancel()
	}
	if shouldAbort && sess != nil {
		sess.Cancel()
	}
}

func (e *joinerEntry) isTerminal() bool {
	if e.sess.Load() == nil {
		e.mu.Lock()
		resolved := e.resolvedLocked()
		e.mu.Unlock()
		return resolved
	}
	st := e.snapshot(false).State
	return st == string(pairing.JoinerStateCompleted) || st == string(pairing.JoinerStateFailed)
}

func (e *joinerEntry) snapshot(includeSecrets bool) api.AuthPairSnapshot {
	sess := e.sess.Load()
	var snap pairing.JoinerSnapshot
	if sess != nil {
		snap = sess.Snapshot()
	}
	now := e.now()
	e.mu.Lock()
	bootedAcc := e.bootedAccount
	bootedPeer := e.bootedPeer
	claimedAcc := e.claimedAccount
	claimExp := e.claimExpiresAt
	claimInFlight := e.claimInFlight
	holdingGranted := e.holdingGrantedLocked(now)
	localCancelled := e.localCancelled
	fallback := e.completedFallback
	overrideErr := e.overrideErr
	e.mu.Unlock()

	if !claimInFlight && claimedAcc != "" && bootedPeer == "" && !fallback && overrideErr == nil && !localCancelled && !now.Before(claimExp) {
		overrideErr = &api.APIError{Code: "pair.expired", Message: "pairing session expired"}
	}

	out := api.AuthPairSnapshot{
		ExpiresAt: snap.ExpiresAt.UTC(),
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
			out.ExpiresAt = claimExp.UTC()
		}
	case snap.Error != nil:
		out.Error = mapPairingSnapshotError(snap.Error)
	}
	return out
}

// holderEntry tracks one engine-scoped holder pairing session and synchronizes
// concurrent teardown callers until the underlying SDK session is terminal.
type holderEntry struct {
	eng  *engine
	sess atomic.Pointer[pairing.HolderSession]
	id   string
	mode pairing.Mode
	subs subsSet

	// Guarded by pairingManager.mu.
	cancelStart context.CancelFunc
	aborted     bool

	startDone  chan struct{}
	cancelOnce sync.Once
	cancelDone chan struct{}
	doneOnce   sync.Once
	done       chan struct{}
}

func (e *holderEntry) notify() {
	if s := e.sess.Load(); s != nil && s.Snapshot().State.Terminal() {
		e.markDone()
	}
	e.subs.notify()
}

func (e *holderEntry) subscribe() (ch <-chan struct{}, unsubscribe func()) {
	return e.subs.subscribe()
}

func (e *holderEntry) markDone() {
	e.doneOnce.Do(func() { close(e.done) })
}

func (e *holderEntry) beginCancel(pm *pairingManager, sess *pairing.HolderSession) {
	s := sess
	if s == nil {
		s = e.sess.Load()
	}
	var (
		ch    <-chan struct{}
		unsub func()
	)
	if s != nil && !s.Snapshot().State.Terminal() {
		ch, unsub = e.subscribe()
		defer unsub()
	}
	e.cancelOnce.Do(func() {
		e.markDone()
		target := sess
		if target == nil {
			target = e.sess.Load()
		}
		if target == nil {
			close(e.cancelDone)
			if pm != nil {
				pm.pruneDrainingHolder(e)
			}
			return
		}
		run := func() {
			defer func() {
				close(e.cancelDone)
				if pm != nil {
					pm.pruneDrainingHolder(e)
				}
			}()
			target.Cancel()
		}
		if pm == nil || !pm.runAsync(run) {
			go run()
		}
	})
	for s != nil && !s.Snapshot().State.Terminal() {
		select {
		case <-ch:
		case <-e.cancelDone:
			return
		}
	}
}

func (e *holderEntry) abortForTeardown(pm *pairingManager) {
	if e.cancelStart != nil {
		e.cancelStart()
	}
	<-e.startDone
	e.beginCancel(pm, nil)
	timer := time.NewTimer(50 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-e.cancelDone:
	case <-timer.C:
	}
	e.notify()
}

func (e *holderEntry) abortAndWaitFull(pm *pairingManager) {
	e.abortForTeardown(pm)
	<-e.cancelDone
	e.notify()
}

func (e *holderEntry) isEndedLocked() bool {
	if e.aborted {
		return true
	}
	s := e.sess.Load()
	if s == nil {
		// Still binding or dialing its relay: counts as active/busy.
		return false
	}
	return s.Snapshot().State.Terminal()
}

func (e *holderEntry) snapshot(includeSecrets bool) api.DevicePairSnapshot {
	snap := e.sess.Load().Snapshot()
	out := api.DevicePairSnapshot{
		ExpiresAt: snap.ExpiresAt.UTC(),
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

// engineSignKey wraps an engine's account signing key and refuses both signing
// and raw seed reads once the engine's context is cancelled.
type engineSignKey struct {
	crypto.PrivKey
	ctx context.Context
}

func (k engineSignKey) Sign(data []byte) ([]byte, error) {
	if k.ctx != nil && k.ctx.Err() != nil {
		return nil, k.ctx.Err()
	}
	sig, err := k.PrivKey.Sign(data)
	if err != nil {
		return nil, err
	}
	if k.ctx != nil && k.ctx.Err() != nil {
		clear(sig)
		return nil, k.ctx.Err()
	}
	return sig, nil
}

func (k engineSignKey) Raw() ([]byte, error) {
	if k.ctx != nil && k.ctx.Err() != nil {
		return nil, k.ctx.Err()
	}
	raw, err := k.PrivKey.Raw()
	if err != nil {
		return nil, err
	}
	if k.ctx != nil && k.ctx.Err() != nil {
		clear(raw)
		return nil, k.ctx.Err()
	}
	return raw, nil
}

// historyRing retains a bounded FIFO set of recent pairing sessions by id.
type historyRing[T any] struct {
	items map[string]T
	order []string
}

func (r *historyRing[T]) get(id string) (T, bool) {
	v, ok := r.items[id]
	return v, ok
}

func (r *historyRing[T]) remember(id string, entry T, keepID string) {
	r.items[id] = entry
	r.order = append(r.order, id)
	for len(r.order) > pairRetainHistory {
		oldest := r.order[0]
		if keepID != "" && oldest == keepID {
			break
		}
		delete(r.items, oldest)
		r.order = r.order[1:]
	}
}

func (r *historyRing[T]) values() []T {
	out := make([]T, 0, len(r.items))
	for _, v := range r.items {
		out = append(out, v)
	}
	return out
}

func (r *historyRing[T]) removeMatching(match func(T) bool) []T {
	var removed []T
	for id, v := range r.items {
		if match(v) {
			removed = append(removed, v)
			delete(r.items, id)
		}
	}
	r.order = slices.DeleteFunc(r.order, func(id string) bool {
		_, ok := r.items[id]
		return !ok
	})
	return removed
}

func newHistoryRing[T any]() historyRing[T] {
	return historyRing[T]{items: make(map[string]T)}
}

// standaloneBootReq carries inputs for an asynchronous standalone pairing boot.
type standaloneBootReq struct {
	entry     *joinerEntry
	sess      *pairing.JoinerSession
	bootCtx   context.Context
	stopBoot  context.CancelFunc
	accountId string
	seed      []byte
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

	mu              sync.Mutex
	stopped         bool
	activeJoiner    *joinerEntry
	joinerHistory   historyRing[*joinerEntry]
	activeHolder    *holderEntry
	holderHistory   historyRing[*holderEntry]
	drainingHolders []*holderEntry
	wrongCodeTimes  []time.Time
	cooldownUntil   time.Time
}

func (pm *pairingManager) resolvePairingRelays() ([]string, error) {
	relays := pm.d.cfg.P2P.PairingRelayURLs()
	if len(relays) > 0 {
		return relays, nil
	}
	if pm.d.cfg.P2P.HasFilteredOnlyPairingRelays() {
		return nil, errPairDisabledFiltered
	}
	return nil, pairing.ErrDisabled
}

// stop cancels all active and retained joiner/holder sessions (including
// in-flight starts and completedFallback joiner sessions) concurrently and
// waits for all pairing goroutines to finish before engine teardown runs.
func (pm *pairingManager) stop() {
	pm.mu.Lock()
	pm.stopped = true
	var joiners []*joinerEntry
	if pm.activeJoiner != nil {
		joiners = append(joiners, pm.activeJoiner)
	}
	for _, entry := range pm.joinerHistory.values() {
		if !slices.Contains(joiners, entry) {
			joiners = append(joiners, entry)
		}
	}
	holders := pm.collectHoldersToAbortLocked(nil)
	pm.mu.Unlock()

	pm.cancel()

	var cancelWG sync.WaitGroup
	for _, j := range joiners {
		cancelWG.Add(1)
		go func(j *joinerEntry) {
			defer cancelWG.Done()
			j.cancel()
			if sess := j.sess.Load(); sess != nil {
				sess.Cancel()
			}
			j.notify()
		}(j)
	}
	for _, h := range holders {
		cancelWG.Add(1)
		go func(h *holderEntry) {
			defer cancelWG.Done()
			h.abortAndWaitFull(pm)
		}(h)
	}
	cancelWG.Wait()
	pm.finishAbortedHolders(holders, true)
	pm.wg.Wait()
}

func (pm *pairingManager) startJoiner(ctx context.Context, req api.AuthPairStartRequest) (*joinerEntry, error) {
	relays, err := pm.resolvePairingRelays()
	if err != nil {
		return nil, err
	}
	if !pm.d.cfg.Managed() {
		if acc, login := pm.d.authState(); acc != "" || login != nil {
			return nil, errPairAlreadyAuth
		}
	}

	mode := pairing.Mode(req.Mode)
	startCtx, cancelStart := mergeCtx(ctx, pm.ctx)
	pm.mu.Lock()
	if pm.stopped {
		pm.mu.Unlock()
		cancelStart()
		return nil, errServerShuttingDown
	}
	if pm.activeJoiner != nil && (!pm.activeJoiner.isTerminal() || pm.activeJoiner.isBootInFlight()) {
		pm.mu.Unlock()
		cancelStart()
		return nil, errPairBusy
	}
	entry := newJoinerEntry(mintPairID(), mode, req.DeviceName, pm.now)
	entry.mu.Lock()
	entry.cancelStart = cancelStart
	entry.mu.Unlock()
	pm.activeJoiner = entry
	pm.mu.Unlock()

	committed := false
	defer func() {
		cancelStart()
		if !committed {
			pm.mu.Lock()
			if pm.activeJoiner == entry {
				pm.activeJoiner = nil
			}
			pm.mu.Unlock()
		}
	}()

	sess, err := pairing.StartJoiner(startCtx, pm.buildJoinerConfig(entry, mode, req, relays))
	if err != nil {
		pm.mu.Lock()
		stopped := pm.stopped
		pm.mu.Unlock()
		if stopped {
			return nil, errServerShuttingDown
		}
		return nil, err
	}

	pm.mu.Lock()
	if pm.stopped || entry.isLocallyCancelledOrResolved() || ctx.Err() != nil {
		stopped := pm.stopped
		pm.mu.Unlock()
		sess.Cancel()
		if stopped {
			return nil, errServerShuttingDown
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, pairing.ErrRejected
	}
	entry.sess.Store(sess)
	pm.joinerHistory.remember(entry.id, entry, activeJoinerID(pm.activeJoiner))
	committed = true
	pm.mu.Unlock()

	// Catch a grant that arrived between StartJoiner returning and entry.sess.Store.
	if !pm.d.cfg.Managed() && sess.Snapshot().State == pairing.JoinerStateGranted {
		pm.onStandaloneGranted(entry)
	}
	entry.notify()
	return entry, nil
}

func (pm *pairingManager) buildJoinerConfig(entry *joinerEntry, mode pairing.Mode, req api.AuthPairStartRequest, relays []string) pairing.JoinerConfig {
	peerName := req.DeviceName
	if peerName == "" {
		peerName = defaultDeviceName()
	}
	cfg := pairing.JoinerConfig{
		Mode:          mode,
		Payload:       req.Payload,
		RelayURLs:     relays,
		AllowInsecure: pm.d.cfg.P2P.Global.InsecureRelay,
		Peer: pairing.PeerInfo{
			Name:    peerName,
			OS:      runtime.GOOS,
			Version: version.Version,
		},
		NetworkId: pm.d.effectiveNetworkID(),
		CheckOffer: func(off pairing.Offer) error {
			return pm.checkOfferNetworkPin(off)
		},
		OnChange: func() {
			entry.notify()
		},
		Timeouts: pm.testTimeouts,
	}
	if !pm.d.cfg.Managed() {
		cfg.OnGranted = func() error {
			pm.onStandaloneGranted(entry)
			return nil
		}
	}
	return cfg
}

// onStandaloneGranted claims the seed synchronously on the SDK session loop
// before any subsequent peer EOF or abort frame can clear it, then starts the
// cancellable standalone boot goroutine.
func (pm *pairingManager) onStandaloneGranted(entry *joinerEntry) {
	sess := entry.sess.Load()
	if sess == nil {
		return
	}
	entry.mu.Lock()
	if entry.localCancelled || entry.resolvedLocked() || entry.seedEverClaimed {
		entry.mu.Unlock()
		return
	}
	accountId, seed, err := sess.TakeSeed()
	if err != nil {
		entry.mu.Unlock()
		return
	}
	baseCtx := pm.ctx
	var cancelBase context.CancelFunc
	if runCtx := pm.d.runCtx; runCtx != nil {
		baseCtx, cancelBase = mergeCtx(pm.ctx, runCtx)
	}
	bootCtx, bootCancel := context.WithCancel(baseCtx)
	stopBoot := func() {
		bootCancel()
		if cancelBase != nil {
			cancelBase()
		}
	}
	entry.seedEverClaimed = true
	entry.bootInFlight = true
	entry.bootCancel = stopBoot
	entry.mu.Unlock()

	pm.startStandaloneBoot(standaloneBootReq{
		entry:     entry,
		sess:      sess,
		bootCtx:   bootCtx,
		stopBoot:  stopBoot,
		accountId: accountId,
		seed:      seed,
	})
}

func (pm *pairingManager) startStandaloneBoot(req standaloneBootReq) {
	started := pm.runAsync(func() {
		defer func() {
			req.stopBoot()
			clear(req.seed)
			req.entry.clearBootInFlight()
		}()

		_, rawKey, err := auth.AccountFromSeed(req.seed)
		if err != nil {
			req.entry.failStandaloneBoot(&api.APIError{Code: "auth.bad_account_key", Message: "invalid account key"})
			pm.runAsync(func() { _ = req.sess.Fail(err) })
			req.entry.notify()
			return
		}
		defer clear(rawKey)

		seedCopy := slices.Clone(req.seed)
		defer clear(seedCopy)
		identity, open, _ := pm.d.credentialForSeed(req.bootCtx, req.accountId, seedCopy, rawKey)
		identity.DeviceName = req.entry.deviceName
		open = loginCredential(identity.Dir, identity.keyPath(), open)

		markCompleted := func(peerId string) {
			req.entry.mu.Lock()
			if !req.entry.resolvedLocked() {
				req.entry.stopClaimTimerLocked()
				req.entry.bootInFlight = false
				req.entry.bootedAccount = req.accountId
				req.entry.bootedPeer = peerId
				req.entry.completedFallback = true
			}
			req.entry.mu.Unlock()
		}

		var committedPeer string
		eng, err := pm.d.bootAccountWithCommit(req.bootCtx, identity, open, bootCommitHooks{
			prePublish: func(*engine) error {
				req.entry.mu.Lock()
				defer req.entry.mu.Unlock()
				if req.entry.localCancelled || req.entry.resolvedLocked() {
					return context.Canceled
				}
				req.entry.publishCommitted = true
				return nil
			},
			postPublish: func(eng *engine) {
				committedPeer = eng.sdk.PeerId()
				markCompleted(committedPeer)
			},
		})
		if errors.Is(err, errAlreadyAuthorized) && eng != nil && eng.sdk != nil {
			committedPeer = eng.sdk.PeerId()
			markCompleted(committedPeer)
			err = nil
		}
		if err != nil {
			if !req.entry.isLocallyCancelledOrResolved() {
				apiErr := mapStandaloneBootError(err)
				pairLog.Warn("paired standalone boot failed", zap.String("code", apiErr.Code), zap.Error(err))
				req.entry.failStandaloneBoot(apiErr)
				pm.runAsync(func() { _ = req.sess.Fail(err) })
			} else {
				req.entry.clearBootInFlight()
			}
			req.entry.notify()
			return
		}

		if committedPeer != "" {
			pm.completeJoinerSession(req.sess, committedPeer)
		}
		req.entry.notify()
	})
	if !started {
		req.stopBoot()
		clear(req.seed)
		req.entry.clearBootInFlight()
	}
}

func (pm *pairingManager) getJoiner(id string) (*joinerEntry, error) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if entry, ok := pm.joinerHistory.get(id); ok && entry.sess.Load() != nil {
		return entry, nil
	}
	return nil, errPairNotFound
}

func (pm *pairingManager) claimJoiner(id string) (api.AuthPairClaimResponse, error) {
	entry, err := pm.getJoiner(id)
	if err != nil {
		return api.AuthPairClaimResponse{}, err
	}
	sess := entry.sess.Load()
	if sess == nil {
		return api.AuthPairClaimResponse{}, errPairNotFound
	}

	entry.mu.Lock()
	if entry.seedEverClaimed || entry.claimInFlight {
		entry.mu.Unlock()
		return api.AuthPairClaimResponse{}, pairing.ErrAlreadyClaimed
	}
	if entry.localCancelled || entry.resolvedLocked() {
		entry.mu.Unlock()
		return api.AuthPairClaimResponse{}, pairing.ErrInvalidState
	}
	claimExp := sess.Snapshot().ExpiresAt
	accountId, seed, err := sess.TakeSeed()
	if err != nil {
		entry.mu.Unlock()
		return api.AuthPairClaimResponse{}, err
	}
	defer clear(seed)

	entry.claimInFlight = true
	entry.claimedAccount = accountId
	entry.mu.Unlock()

	now := pm.now()
	if claimExp.IsZero() || !now.Before(claimExp) {
		ttl := pm.testTimeouts.StepTTL
		if ttl <= 0 {
			ttl = 2 * time.Minute
		}
		claimExp = now.Add(ttl)
	}
	d := claimExp.Sub(now)
	if d < time.Millisecond {
		d = time.Millisecond
	}

	entry.mu.Lock()
	entry.claimInFlight = false
	if entry.localCancelled || entry.resolvedLocked() {
		entry.claimedAccount = ""
		entry.mu.Unlock()
		return api.AuthPairClaimResponse{}, pairing.ErrInvalidState
	}
	entry.seedEverClaimed = true
	entry.claimExpiresAt = claimExp
	entry.claimTimer = time.AfterFunc(d, func() {
		if entry.expireClaim() {
			pm.runAsync(func() { sess.Cancel() })
			entry.notify()
		}
	})
	entry.mu.Unlock()

	return api.AuthPairClaimResponse{
		AccountId:  accountId,
		AccountKey: base64.StdEncoding.EncodeToString(seed),
	}, nil
}

func (pm *pairingManager) claimedDeviceName(accountId string) string {
	pm.mu.Lock()
	entry := pm.activeJoiner
	pm.mu.Unlock()
	if entry == nil || entry.sess.Load() == nil || !entry.hasPendingClaim(accountId) {
		return ""
	}
	return entry.deviceName
}

// notifyAccountBooted completes any active managed joiner session whose claimed
// account just booted (or was already authorized). Waits briefly for wire done
// delivery so healthy holders free their slot before POST /v1/auth returns,
// while dead relays unblock within pairCompleteWait.
func (pm *pairingManager) notifyAccountBooted(accountId, peerId string) {
	if accountId == "" || peerId == "" {
		return
	}
	pm.mu.Lock()
	entry := pm.activeJoiner
	pm.mu.Unlock()
	if entry == nil {
		return
	}
	sess := entry.sess.Load()
	if sess == nil {
		return
	}
	if !entry.completeClaimedBoot(accountId, peerId) {
		return
	}
	pm.completeJoinerSession(sess, peerId)
	entry.notify()
}

func (pm *pairingManager) completeJoinerSession(sess *pairing.JoinerSession, peerId string) {
	if sess == nil || peerId == "" {
		return
	}
	done := make(chan struct{})
	if !pm.runAsync(func() {
		defer close(done)
		_ = sess.Complete(peerId)
	}) {
		sess.Cancel()
		return
	}
	timer := time.NewTimer(pairCompleteWait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	case <-pm.ctx.Done():
	}
}

func (pm *pairingManager) cooldownRemaining() time.Duration {
	now := pm.now()
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if now.Before(pm.cooldownUntil) {
		return pm.cooldownUntil.Sub(now)
	}
	return 0
}

func (pm *pairingManager) startHolder(ctx context.Context, eng *engine, req api.DevicePairStartRequest) (*holderEntry, error) {
	if eng == nil || (eng.ctx != nil && eng.ctx.Err() != nil) {
		return nil, errPairNotFound
	}
	relays, err := pm.resolvePairingRelays()
	if err != nil {
		return nil, err
	}

	startCtx, stopStart := pm.holderStartContext(ctx, eng)
	entry, err := pm.reserveHolderSlot(eng, pairing.Mode(req.Mode), stopStart)
	if err != nil {
		stopStart()
		return nil, err
	}

	committed := false
	defer func() {
		stopStart()
		if !committed {
			pm.mu.Lock()
			if pm.activeHolder == entry {
				pm.activeHolder = nil
			}
			pm.mu.Unlock()
			entry.markDone()
		}
		close(entry.startDone)
	}()

	sess, err := pairing.StartHolder(startCtx, pairing.HolderConfig{
		Mode:          entry.mode,
		Payload:       req.Payload,
		RelayURLs:     relays,
		AllowInsecure: pm.d.cfg.P2P.Global.InsecureRelay,
		SignKey:       engineSignKey{PrivKey: eng.signKey, ctx: eng.ctx},
		AccountId:     eng.account,
		AccountName:   accountDisplayName(startCtx, eng),
		NetworkId:     pm.d.effectiveNetworkID(),
		OnWrongCode:   pm.recordWrongCode,
		OnChange:      entry.notify,
		Timeouts:      pm.testTimeouts,
	})
	if err != nil {
		return nil, pm.classifyHolderStartErr(eng, entry, err)
	}

	pm.mu.Lock()
	if pm.stopped || entry.aborted || (eng.ctx != nil && eng.ctx.Err() != nil) || ctx.Err() != nil {
		stopped := pm.stopped
		aborted := entry.aborted || (eng.ctx != nil && eng.ctx.Err() != nil)
		pm.mu.Unlock()
		entry.beginCancel(pm, sess)
		if stopped {
			return nil, errServerShuttingDown
		}
		if aborted {
			return nil, errPairNotFound
		}
		return nil, ctx.Err()
	}
	entry.sess.Store(sess)
	pm.holderHistory.remember(entry.id, entry, activeHolderID(pm.activeHolder))
	committed = true
	pm.mu.Unlock()

	if eng.ctx != nil {
		eng.spawn(func(ctx context.Context) {
			select {
			case <-ctx.Done():
				pm.clearHolderEngine(eng)
			case <-entry.done:
			}
		})
	}
	return entry, nil
}

func (pm *pairingManager) holderStartContext(ctx context.Context, eng *engine) (startCtx context.Context, stop func()) {
	baseCtx := ctx
	var cancelReqEng context.CancelFunc
	if eng.ctx != nil {
		baseCtx, cancelReqEng = mergeCtx(ctx, eng.ctx)
	}
	startCtx, cancelStart := mergeCtx(baseCtx, pm.ctx)
	return startCtx, func() {
		cancelStart()
		if cancelReqEng != nil {
			cancelReqEng()
		}
	}
}

func (pm *pairingManager) reserveHolderSlot(eng *engine, mode pairing.Mode, stopStart context.CancelFunc) (*holderEntry, error) {
	now := pm.now()
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.stopped {
		return nil, errServerShuttingDown
	}
	if eng.ctx != nil && eng.ctx.Err() != nil {
		return nil, errPairNotFound
	}
	if now.Before(pm.cooldownUntil) {
		return nil, &pairCooldownError{retryAfter: pm.cooldownUntil.Sub(now)}
	}
	if pm.activeHolder != nil && !pm.activeHolder.isEndedLocked() {
		return nil, errPairBusy
	}
	entry := newHolderEntry(mintPairID(), mode, eng)
	entry.cancelStart = stopStart
	pm.activeHolder = entry
	return entry, nil
}

func (pm *pairingManager) classifyHolderStartErr(eng *engine, entry *holderEntry, err error) error {
	pm.mu.Lock()
	stopped := pm.stopped
	aborted := entry.aborted
	pm.mu.Unlock()
	if stopped {
		return errServerShuttingDown
	}
	if aborted || (eng.ctx != nil && eng.ctx.Err() != nil) {
		return errPairNotFound
	}
	return err
}

func (pm *pairingManager) getHolder(eng *engine, id string) (*holderEntry, error) {
	if eng == nil {
		return nil, errPairNotFound
	}
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if entry, ok := pm.holderHistory.get(id); ok && !entry.aborted && entry.eng == eng && entry.sess.Load() != nil {
		return entry, nil
	}
	return nil, errPairNotFound
}

func (pm *pairingManager) collectHoldersToAbortLocked(match *engine) []*holderEntry {
	var out []*holderEntry
	add := func(entry *holderEntry) {
		entry.aborted = true
		if !slices.Contains(out, entry) {
			out = append(out, entry)
		}
		if !slices.Contains(pm.drainingHolders, entry) {
			pm.drainingHolders = append(pm.drainingHolders, entry)
		}
	}
	if pm.activeHolder != nil && (match == nil || pm.activeHolder.eng == match) {
		add(pm.activeHolder)
		pm.activeHolder = nil
	}
	for _, entry := range pm.holderHistory.values() {
		if match == nil || entry.eng == match {
			add(entry)
		}
	}
	for _, entry := range pm.drainingHolders {
		if match == nil || entry.eng == match {
			add(entry)
		}
	}
	return out
}

func (pm *pairingManager) pruneDrainingHolder(target *holderEntry) {
	pm.mu.Lock()
	pm.drainingHolders = slices.DeleteFunc(pm.drainingHolders, func(entry *holderEntry) bool {
		return entry == target
	})
	pm.mu.Unlock()
}

func (pm *pairingManager) finishAbortedHolders(victims []*holderEntry, waitComplete bool) {
	if len(victims) == 0 {
		return
	}
	pm.mu.Lock()
	pm.holderHistory.removeMatching(func(entry *holderEntry) bool {
		return slices.Contains(victims, entry)
	})
	pm.drainingHolders = slices.DeleteFunc(pm.drainingHolders, func(entry *holderEntry) bool {
		if !slices.Contains(victims, entry) {
			return false
		}
		if waitComplete {
			return true
		}
		select {
		case <-entry.cancelDone:
			return true
		default:
			return false
		}
	})
	pm.mu.Unlock()
}

func (pm *pairingManager) clearHolderEngine(eng *engine) {
	if eng == nil {
		return
	}
	pm.mu.Lock()
	victims := pm.collectHoldersToAbortLocked(eng)
	pm.mu.Unlock()

	var wg sync.WaitGroup
	for _, entry := range victims {
		wg.Add(1)
		go func(entry *holderEntry) {
			defer wg.Done()
			entry.abortForTeardown(pm)
		}(entry)
	}
	wg.Wait()
	pm.finishAbortedHolders(victims, false)
}

func (pm *pairingManager) runAsync(fn func()) bool {
	pm.mu.Lock()
	if pm.stopped {
		pm.mu.Unlock()
		return false
	}
	pm.wg.Add(1)
	pm.mu.Unlock()
	go func() {
		defer pm.wg.Done()
		fn()
	}()
	return true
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

func (d *deps) pairingMgr() *pairingManager {
	d.pairingOnce.Do(func() {
		d.pairing.Store(newPairingManager(d))
	})
	return d.pairing.Load()
}

func (d *deps) beginShutdown() {
	d.authMu.Lock()
	d.shuttingDown = true
	d.flushAndClearTornWallets()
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

func activeJoinerID(e *joinerEntry) string {
	if e == nil {
		return ""
	}
	return e.id
}

func activeHolderID(e *holderEntry) string {
	if e == nil {
		return ""
	}
	return e.id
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
		subs:       newSubsSet(),
	}
}

func newHolderEntry(id string, mode pairing.Mode, eng *engine) *holderEntry {
	return &holderEntry{
		eng:        eng,
		id:         id,
		mode:       mode,
		subs:       newSubsSet(),
		startDone:  make(chan struct{}),
		cancelDone: make(chan struct{}),
		done:       make(chan struct{}),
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
		joinerHistory: newHistoryRing[*joinerEntry](),
		holderHistory: newHistoryRing[*holderEntry](),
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

func isAllowedPlainTextFormat(r rune) bool {
	switch {
	case r == '\u200c', r == '\u200d', r == '\u200e', r == '\u200f':
		return true
	case r >= '\U000e0030' && r <= '\U000e0039':
		return true
	case r >= '\U000e0061' && r <= '\U000e007a':
		return true
	case r == '\U000e007f':
		return true
	default:
		return false
	}
}

func sanitizePlainText(s string, maxRunes int) string {
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= maxRunes {
			break
		}
		if r == utf8.RuneError || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
			(unicode.Is(unicode.Cf, r) && !isAllowedPlainTextFormat(r)) ||
			r == '\u115f' || r == '\u1160' || r == '\u3164' || r == '\uffa0' || r == '\u2800' {
			continue
		}
		b.WriteRune(r)
		count++
	}
	out := strings.TrimSpace(b.String())
	for _, r := range out {
		if unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) ||
			unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Mc, r) || unicode.Is(unicode.Me, r) {
			continue
		}
		if unicode.IsGraphic(r) {
			return out
		}
	}
	return ""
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
	case errors.Is(err, errPairBusy):
		return pairHTTPError{status: http.StatusConflict, code: "pair.busy", message: "another pairing session is already active in this role"}
	case errors.Is(err, pairing.ErrBusy):
		return pairHTTPError{status: http.StatusConflict, code: "pair.busy", message: "peer pairing session is already claimed"}
	case errors.Is(err, errPairAlreadyAuth):
		return pairHTTPError{status: http.StatusConflict, code: "auth.already_authorized", message: "server already runs an account"}
	case errors.Is(err, errPairDisabledFiltered):
		return pairHTTPError{status: http.StatusConflict, code: "pair.disabled", message: "pairing is disabled (none of the configured p2p.global.relayUrls are compatible with pairing)"}
	case errors.Is(err, pairing.ErrDisabled):
		return pairHTTPError{status: http.StatusConflict, code: "pair.disabled", message: "pairing is disabled (no relay URLs configured or P2P disabled)"}
	case errors.Is(err, pairing.ErrBadPayload):
		return pairHTTPError{status: http.StatusBadRequest, code: "pair.bad_payload", message: "invalid pairing token or unlisted relay URL"}
	case errors.Is(err, pairing.ErrWrongRole):
		return pairHTTPError{status: http.StatusBadRequest, code: "pair.wrong_role", message: "pairing token role matches this device's role"}
	case errors.Is(err, pairing.ErrBadCode):
		return pairHTTPError{status: http.StatusBadRequest, code: "pair.bad_code", message: "verification code must be 6 digits"}
	case errors.Is(err, pairing.ErrWrongCode):
		return pairHTTPError{status: http.StatusBadRequest, code: "pair.wrong_code", message: "wrong verification code"}
	case errors.Is(err, pairing.ErrProtocolError):
		return pairHTTPError{status: http.StatusBadRequest, code: "pair.protocol_error", message: "pairing protocol error"}
	case errors.Is(err, pairing.ErrBadPeerInfo):
		return pairHTTPError{status: http.StatusBadRequest, code: "request.invalid_field", message: "invalid deviceName", details: map[string]any{"field": "deviceName"}}
	case errors.Is(err, pairing.ErrInvalidState):
		return pairHTTPError{status: http.StatusConflict, code: "pair.invalid_state", message: "action is not valid in the session's current state"}
	case errors.Is(err, pairing.ErrAlreadyClaimed):
		return pairHTTPError{status: http.StatusConflict, code: "pair.already_claimed", message: "account seed was already claimed from this session"}
	case errors.Is(err, pairing.ErrExpired):
		return pairHTTPError{status: http.StatusConflict, code: "pair.expired", message: "pairing session expired"}
	case errors.Is(err, pairing.ErrRejected):
		return pairHTTPError{status: http.StatusConflict, code: "pair.rejected", message: "pairing session was cancelled or rejected"}
	case errors.Is(err, pairing.ErrRelayUnreachable):
		return pairHTTPError{status: http.StatusServiceUnavailable, code: "pair.relay_unreachable", message: "no pairing relay could be reached"}
	case errors.Is(err, pairing.ErrPeerDisconnected):
		return pairHTTPError{status: http.StatusServiceUnavailable, code: "pair.peer_disconnected", message: "peer disconnected"}
	default:
		return pairHTTPError{status: http.StatusInternalServerError, code: "internal", message: "pairing error"}
	}
}
