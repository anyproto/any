package server

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	anysyncsdk "github.com/anyproto/any-sync-sdk"
	"github.com/anyproto/any-sync-sdk/space"

	"github.com/anyproto/any/internal/api"
)

// wireEvent is the payload an account/space-scope event travels as on
// the SDK pub/sub. Deliberately minimal: scope and spaceId are implied
// by where the message arrives, and the sender is stamped from the
// verified message signature — anything a payload claimed about its
// sender would be untrusted, so it isn't carried at all.
type wireEvent struct {
	Type   string          `json:"type"`
	Target string          `json:"target,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
}

// eventsBridge refcounts local SSE interest into SDK pub/sub
// subscriptions: the first subscriber whose filter needs a pattern on
// a scope subscribes it, the last drops it — idle spaces cost
// nothing, and N identical filters share one SDK subscription
// (respecting the per-space pattern budget).
//
// Because the SDK fires every subscription whose pattern matches a
// message, overlapping active patterns would deliver duplicates. The
// bridge therefore keeps the full desired multiset per scope but only
// subscribes its maximal (pairwise-disjoint) cover — see
// maximalPatterns.
type eventsBridge struct {
	d *deps
	// resolve maps a scope key ("" = account) to its PubSub handle on
	// the SDK the caller is working against — passed in, never read
	// off deps, so an engine goroutine outliving a drain cannot touch
	// a cleared field. A field so tests can substitute a fake transport.
	resolve func(ctx context.Context, sdk *anysyncsdk.SDK, key string) (space.PubSubAPI, error)

	mu     sync.Mutex
	scopes map[string]*bridgeScope // key: spaceId, "" = account (tech space)
	// gen counts detaches. An acquisition resolves its PubSub handle
	// outside the lock; one that raced a detach must not seed the next
	// engine's scope with the previous engine's handle.
	gen uint64
	// removals counts the spaces that left the account's list.
	removals int
}

// errBridgeDetached: the engine went away between resolving a scope's
// PubSub handle and registering the interest.
var errBridgeDetached = errors.New("events bridge detached")

// detach drops every pub/sub interest and scope: the engine behind the
// handles is being torn down. A release that acquired under an
// earlier generation (a subscriber, or the process interest of an
// engine whose drain timed out) is a no-op; the next engine's
// acquisitions build fresh scopes through resolve, which reads the
// live SDK.
func (b *eventsBridge) detach() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, sc := range b.scopes {
		for _, cancel := range sc.active {
			cancel()
		}
	}
	b.scopes = make(map[string]*bridgeScope)
	b.gen++
}

// scopeState follows the space of a scope through a delete and a re-join.
type scopeState uint8

const (
	scopeLive     scopeState = iota
	scopeDropped             // the space was deleted: the SDK ends the subscriptions in active
	scopeBack                // the space is active again, active is stale
	scopeRenewing            // renewScope runs for it
)

type bridgeScope struct {
	ps      space.PubSubAPI
	desired map[string]int    // pattern → refcount across live SSE subscribers
	active  map[string]func() // maximal cover actually subscribed → cancel
	state   scopeState
	// retryScheduled dedups pending resync retries after a failed
	// re-subscribe (see scheduleResyncRetryLocked).
	retryScheduled bool
}

// bridgeResyncRetry is the delay before retrying a failed re-subscribe
// on the release path. Without it a transient SDK error there would
// strand the remaining subscribers — including the standing process
// interest, which has no reconnect path — with no active interest
// until restart. Variable for tests.
var bridgeResyncRetry = 5 * time.Second

func newEventsBridge(d *deps) *eventsBridge {
	b := &eventsBridge{d: d, scopes: make(map[string]*bridgeScope)}
	b.resolve = func(ctx context.Context, sdk *anysyncsdk.SDK, key string) (space.PubSubAPI, error) {
		if sdk == nil {
			return nil, errBridgeDetached
		}
		if key == "" {
			return sdk.PubSub(), nil
		}
		sp, err := sdk.Spaces().Get(ctx, key)
		if err != nil {
			return nil, err
		}
		return sp.PubSub(), nil
	}
	return b
}

// eventsNet lazily creates the bridge on first network-scope use.
func (d *deps) eventsNet() *eventsBridge {
	d.bridgeOnce.Do(func() { d.bridge = newEventsBridge(d) })
	return d.bridge
}

// followSpaces subscribes the scope of a space again when the space is
// back, until the engine ends: the SSE subscribers of a deleted space stay
// connected, and the account can join the space again. It follows the space
// list by the time it returns.
//
// What runs for the engine checks its ctx under mu: the ctx ends before
// detach, so a late event or renewal leaves the next engine's scopes alone.
func (b *eventsBridge) followSpaces(eng *engine) {
	kick := make(chan struct{}, 1)
	cancel := eng.sdk.Spaces().Subscribe(func(ev space.SpaceListEvent) {
		if !b.noteSpaces(eng.ctx, ev) {
			return
		}
		select {
		case kick <- struct{}{}:
		default:
		}
	})
	eng.spawn(func(ctx context.Context) {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case <-kick:
			}
			for _, key := range b.takeBack(ctx) {
				eng.spawn(func(ctx context.Context) { b.renewScope(ctx, eng.sdk, key) })
			}
		}
	})
}

// noteSpaces records which scopes lost their space and which got it back;
// it reports whether one is to be renewed.
func (b *eventsBridge) noteSpaces(ctx context.Context, ev space.SpaceListEvent) (back bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ctx.Err() != nil {
		return false
	}
	b.removals += len(ev.Removed)
	for _, id := range ev.Removed {
		if sc := b.scopes[id]; sc != nil {
			sc.state = scopeDropped
		}
	}
	for _, info := range slices.Concat(ev.Added, ev.Updated) {
		sc := b.scopes[info.Id]
		if sc != nil && sc.state == scopeDropped && info.Status == space.StatusActive {
			sc.state = scopeBack
			back = true
		}
	}
	return back
}

// takeBack marks the scopes whose space is back as renewing and returns
// their keys.
func (b *eventsBridge) takeBack(ctx context.Context) (keys []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ctx.Err() != nil {
		return nil
	}
	for key, sc := range b.scopes {
		if sc.state == scopeBack {
			sc.state = scopeRenewing
			keys = append(keys, key)
		}
	}
	return keys
}

// renewScope retries resubscribe until the scope is live, its space is
// gone again, or ctx ends.
func (b *eventsBridge) renewScope(ctx context.Context, sdk *anysyncsdk.SDK, key string) {
	for b.renewing(key) {
		err := b.resubscribe(ctx, sdk, key)
		if err == nil || ctx.Err() != nil {
			return
		}
		handlerLog.Warn("events bridge resubscribe failed; will retry",
			zap.String("spaceId", key), zap.Error(err))
		select {
		case <-ctx.Done():
			return
		case <-time.After(bridgeResyncRetry):
		}
	}
}

func (b *eventsBridge) renewing(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	sc := b.scopes[key]
	return sc != nil && sc.state == scopeRenewing
}

func (b *eventsBridge) resubscribe(ctx context.Context, sdk *anysyncsdk.SDK, key string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	// Loading the space waits out its offload, which ends the
	// subscriptions, and messages reach a loaded space only. The load is
	// shared with other callers, so it gets no deadline of its own.
	ps, err := b.resolveLocked(ctx, sdk, key)
	if err != nil {
		return err
	}
	sc := b.scopes[key]
	if sc == nil || sc.state != scopeRenewing {
		return nil
	}
	return b.renewLocked(key, sc, ps)
}

// resolveLocked resolves the PubSub handle of a scope. A space deleted
// meanwhile is asked for again: that handle is dead, or its space is not
// loaded. Called with b.mu held, which it gives up while it resolves:
// Spaces().Get can hit storage and the network.
func (b *eventsBridge) resolveLocked(ctx context.Context, sdk *anysyncsdk.SDK, key string) (space.PubSubAPI, error) {
	for gen := b.gen; ; {
		removals := b.removals
		b.mu.Unlock()
		ps, err := b.resolve(ctx, sdk, key)
		b.mu.Lock()
		switch {
		case err != nil:
			return nil, err
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case b.gen != gen:
			return nil, errBridgeDetached
		case b.removals == removals:
			return ps, nil
		}
	}
}

// renewLocked replaces the stale subscriptions of a scope whose space is
// back with ones on ps. Called with b.mu held.
func (b *eventsBridge) renewLocked(key string, sc *bridgeScope, ps space.PubSubAPI) error {
	stale := sc.active
	sc.ps, sc.active = ps, make(map[string]func(), len(stale))
	if err := b.resyncLocked(key, sc); err != nil {
		for _, cancel := range sc.active {
			cancel()
		}
		sc.active = stale
		return err
	}
	sc.state = scopeLive
	// After the new subscriptions: a cancel that leaves a pattern without
	// one withdraws the interest from the peers.
	for _, cancel := range stale {
		cancel()
	}
	return nil
}

// acquire registers patterns on the account scope (when wantAccount)
// and on each listed space, returning a release that undoes exactly
// this acquisition. On any error the partial acquisition is rolled
// back and (nil, err) returned — the caller maps it onto the wire.
func (b *eventsBridge) acquire(ctx context.Context, sdk *anysyncsdk.SDK, wantAccount bool, spaceIds []string, patterns []string) (func(), error) {
	if len(patterns) == 0 || (!wantAccount && len(spaceIds) == 0) {
		return func() {}, nil
	}
	// A request whose engine is going away (its ctx is cancelled with
	// the engine's) must not seed a scope with that engine's handle.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var keys []string
	if wantAccount {
		keys = append(keys, "")
	}
	keys = append(keys, spaceIds...)

	// Each scope is counted in one bridge generation; a detach wipes
	// that generation, and a release after it must not touch the next
	// engine's scope under the same key.
	type held struct {
		key string
		gen uint64
	}
	var acquired []held
	release := func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		for _, h := range acquired {
			if h.gen == b.gen {
				b.releaseLocked(h.key, patterns)
			}
		}
	}
	for _, key := range keys {
		gen, err := b.acquireScope(ctx, sdk, key, patterns)
		if err != nil {
			release()
			return nil, err
		}
		acquired = append(acquired, held{key: key, gen: gen})
	}
	return release, nil
}

// acquireScope registers patterns on one scope and returns the bridge
// generation it was counted in.
func (b *eventsBridge) acquireScope(ctx context.Context, sdk *anysyncsdk.SDK, key string, patterns []string) (uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ps, err := b.resolveLocked(ctx, sdk, key)
	if err != nil {
		return 0, err
	}
	sc := b.scopes[key]
	if sc == nil {
		sc = &bridgeScope{ps: ps, desired: make(map[string]int), active: make(map[string]func())}
		b.scopes[key] = sc
	}
	for _, p := range patterns {
		sc.desired[p]++
	}
	subscribe := b.resyncLocked
	if sc.state != scopeLive {
		// The space just loaded, so it is back.
		subscribe = func(key string, sc *bridgeScope) error { return b.renewLocked(key, sc, ps) }
	}
	if err := subscribe(key, sc); err != nil {
		b.releaseLocked(key, patterns) // roll back, sweeping the scope if now empty
		return 0, err
	}
	return b.gen, nil
}

func (b *eventsBridge) releaseLocked(key string, patterns []string) {
	sc := b.scopes[key]
	if sc == nil {
		return
	}
	for _, p := range patterns {
		if sc.desired[p]--; sc.desired[p] <= 0 {
			delete(sc.desired, p)
		}
	}
	if len(sc.desired) > 0 && sc.state != scopeLive {
		return // the renewal subscribes what is left
	}
	// A failed re-subscribe here would strand the remaining subscribers
	// with no active interest and no wire signal — log and keep
	// retrying in the background until the desired set is satisfied.
	if err := b.resyncLocked(key, sc); err != nil {
		handlerLog.Error("events bridge resubscribe failed; retrying",
			zap.String("spaceId", key), zap.Error(err))
		// Captured here, inside a gated request, where the engine ctx
		// is stable — the timer must not read the live field.
		b.scheduleResyncRetryLocked(key, sc, b.d.backgroundCtx())
	}
	if len(sc.desired) == 0 {
		delete(b.scopes, key)
	}
}

// scheduleResyncRetryLocked arms one delayed resync for the scope
// (deduped via retryScheduled), rescheduling itself while the resync
// keeps failing. Stops when the scope is swept, the desired set is
// satisfied, or the engine it was armed under goes away. Called with
// b.mu held.
func (b *eventsBridge) scheduleResyncRetryLocked(key string, sc *bridgeScope, engCtx context.Context) {
	if sc.retryScheduled {
		return
	}
	sc.retryScheduled = true
	time.AfterFunc(bridgeResyncRetry, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if engCtx.Err() != nil {
			return
		}
		sc := b.scopes[key]
		if sc == nil {
			return
		}
		sc.retryScheduled = false
		if sc.state != scopeLive {
			return
		}
		if err := b.resyncLocked(key, sc); err != nil {
			handlerLog.Warn("events bridge resync retry failed; will retry",
				zap.String("spaceId", key), zap.Error(err))
			b.scheduleResyncRetryLocked(key, sc, engCtx)
		}
	})
}

// resyncLocked diffs the scope's active subscriptions against the
// maximal cover of its desired set: cancel what's no longer maximal,
// subscribe what became maximal. Called with b.mu held.
func (b *eventsBridge) resyncLocked(key string, sc *bridgeScope) error {
	want := make(map[string]bool)
	for _, p := range maximalPatterns(sc.desired) {
		want[p] = true
	}
	for p, cancel := range sc.active {
		if !want[p] {
			cancel()
			delete(sc.active, p)
		}
	}
	for p := range want {
		if _, ok := sc.active[p]; ok {
			continue
		}
		cancel, err := sc.ps.Subscribe(p, b.deliver(key))
		if err != nil {
			return err
		}
		sc.active[p] = cancel
	}
	return nil
}

// deliver bridges one pub/sub message into the local hub. The
// callback runs on the SDK's single dispatch goroutine and must not
// block — hub.publish is non-blocking by construction. Malformed
// payloads are dropped silently: the `ev/` namespace is open to every
// space member, including non-`any` clients.
func (b *eventsBridge) deliver(key string) func(space.PubSubMessage) {
	return func(msg space.PubSubMessage) {
		var w wireEvent
		if err := json.Unmarshal(msg.Payload, &w); err != nil {
			return
		}
		if w.Type == "" || len(w.Type) > eventTypeMaxLen || !eventTypeRe.MatchString(w.Type) {
			return
		}
		if w.Target != "" && !eventTargetRe.MatchString(w.Target) {
			return
		}
		// A self-owned type is only trusted from its acc/ namespace —
		// a payload claiming one on a plain ev/ topic (reachable via a
		// broad local interest) would bypass the ownership guarantee.
		if selfOwnedEventTypes[w.Type] && !strings.HasPrefix(msg.Topic, eventAccTopicPrefix) {
			return
		}
		ev := api.Event{
			Type:   w.Type,
			Target: w.Target,
			Data:   w.Data,
			Sender: &api.EventSender{Identity: msg.SenderIdentity, Self: msg.Self},
		}
		if key == "" {
			ev.Scope = api.EventScopeAccount
		} else {
			ev.Scope = api.EventScopeSpace
			ev.SpaceId = msg.SpaceId
		}
		b.d.eventsHub().publish(ev)
	}
}
