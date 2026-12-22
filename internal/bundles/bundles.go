// Package bundles wires the HTTP bundles surface onto the SDK's
// per-space bundles registry (any-sync-sdk docs/bundles.md).
//
// A bundle is one root object registered under a stable id, with every
// setup object hanging off it, so the converged root id transitively
// names the whole install and children are re-derivable on any device.
//
// The root comes in two shapes. A CREATED root gets a fresh id, so two
// devices installing while apart mint two: the registry converges on
// one winner, keeps the others in Bundle.Losers, and children bind by
// ParentId so cleaning up a loser is one cascade delete. A DERIVED
// root (Install.Derived) is computed from the bundle id, so every
// device lands on the same one and no fork is possible — at the price
// of permanence, a derived tree being undeletable.
//
// The server registers nothing of its own: clients declare what they
// install, so this package is a generic engine, not a catalog.
// Deleting a loser is the CLIENT's decision — only it knows whether
// the loser's content was worth merging — so the engine only enforces
// what is decidable without knowing the content: nothing is installed
// into a registry that has not reached this device, and a loser is
// deletable only once it has demonstrably stopped arriving.
package bundles

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anyproto/any-store/v2/query"
	"github.com/anyproto/any-sync/app/logger"
	"go.uber.org/zap"

	"github.com/anyproto/any-sync-sdk/space"
)

var log = logger.NewNamed("bundles")

var (
	// ErrNotInstalled reports that the space carries no live record for
	// the bundle id.
	ErrNotInstalled = errors.New("bundle not installed")
	// ErrRootNotLocal reports that the winning root's tree has not
	// reached this device, so its id is not writable yet. Retryable —
	// the answer changes as the space syncs.
	ErrRootNotLocal = errors.New("bundle root not local")
	// ErrRegistryNotSynced reports that the space's registry has not
	// reached this device: the space was downloaded and its index has
	// not arrived, so a read would show nothing and an install would be
	// made blind. Retryable — the answer changes as the space syncs.
	ErrRegistryNotSynced = errors.New("bundle registry not synced")
	// ErrLoserNotReady reports that a losing root is still arriving:
	// not yet fully synced, or still inside the quiescence window.
	// Retryable.
	ErrLoserNotReady = errors.New("bundle loser not ready")
)

// Install is one bundle to register, as the caller declared it.
type Install struct {
	// RootProperties seeds the root's property values, keyed
	// owner → propId → value.
	RootProperties map[string]map[string]any
	// Layout seeds the root definition's layout metadata on install;
	// adopt never patches it. Needs a declaration — the SDK refuses it
	// alone and refuses it with Collection.
	Layout map[string]any
	// Id is the registry record id — permanent and versioned.
	Id string
	// Name is the display name. The SDK stamps it as `any.name` on a
	// freshly created root, which is also what puts the root's tree in
	// the head-sync diff.
	Name string
	// XKey is the root definition's handle (`type.xkey` /
	// `collection.xkey`) — what a client resolves it by and what other
	// declarations' relation targets name. An XKey alone declares a
	// marker (no columns, no parts). Written on install; adopt never
	// patches it.
	XKey string
	// RootType is the root's one type (`any.type`) — refused next to a
	// declaration, whose root carries its marker there. RootCollections
	// are the collections the root is filed under at birth (a `miniapp`
	// root); on a derived or declaring root a collection the root lacks
	// is added on adopt.
	RootType        string
	RootCollections []string
	// Parts are declared on the root at install (derived or created);
	// the root is then a type definition (typeId = rootId) — objects of
	// that type take its datasets, and so does the root itself (a
	// definition implements itself). Refused with Collection.
	Parts []space.PartDraft
	// Properties are declared on the root at install with ids derived
	// from (root, xKey), so concurrent installs mint one column per
	// handle. Every draft carries an XKey.
	Properties []space.PropertyDraft
	// Derived installs the bundle on the root DERIVED from its id
	// instead of a created one: the same root id on every device,
	// computed offline, so concurrent installs cannot fork.
	//
	// The price is permanence — a derived tree cannot be deleted, so
	// the bundle can never be uninstalled. For setups that must exist
	// on both sides of a partition (a space's chat, and above all a
	// 1-1's, where nobody is the owner) that is the point; for
	// anything a user may remove it is the wrong trade.
	Derived bool
	// Hidden seeds the root definition's listing visibility on install
	// (explicit; adopt never patches it). Needs a declaration — the SDK
	// refuses it alone.
	Hidden bool
	// Collection makes the declaration a collection instead of a type.
	Collection bool
	// SystemInstall marks the server's own catalog install: it lifts the
	// reserved-module refusal (the SDK's SystemInstall ensure option).
	// Never set from client input.
	SystemInstall bool
}

// DeclaresType reports whether the install makes the root a type
// definition — Parts, Properties or an XKey without Collection (the
// SDK's EnsureBundleRequest.DeclaresType rule); DeclaresCollection the
// collection form; Declares either.
func (i Install) DeclaresType() bool {
	return !i.Collection && (len(i.Parts) > 0 || len(i.Properties) > 0 || i.XKey != "")
}

func (i Install) DeclaresCollection() bool {
	return i.Collection && (len(i.Properties) > 0 || i.XKey != "")
}

func (i Install) Declares() bool { return i.DeclaresType() || i.DeclaresCollection() }

// ReservedIdPrefix marks the bundle ids the server's embedded catalog
// owns. A client install under it is refused; the prefix is the rule,
// the catalog its only writer.
const ReservedIdPrefix = "system:"

// ReservedId reports whether a bundle id is under the server's prefix.
func ReservedId(id string) bool { return strings.HasPrefix(id, ReservedIdPrefix) }

// Resolver installs bundles and deletes their losing roots, carrying
// the timing decisions that must not be re-made from scratch on every
// call.
//
// A losing root is deleted only once it has stopped moving: its tree
// arrives change by change, so a client that merged "everything" from
// a half-arrived loser merged only what had landed. Resolver therefore
// requires the SDK to report the root as fully synced AND waits out
// Grace from the first time this process saw the loser listed.
type Resolver struct {
	// Grace is how long a losing root must have been observed before
	// it may be deleted. Set at construction; tests shorten it.
	Grace time.Duration
	// RetryDelay is the first backoff step of ResolveRetry; each pass
	// doubles it up to a ten-minute cap. Set at construction; tests
	// shorten it.
	RetryDelay time.Duration
	// IndexWait bounds the convergence wait of a 1-1 space, the one
	// kind whose registry is not gated on a local index (see gate) —
	// for a derived install too, where expiring it is not a refusal
	// but is not free either (see converge). Set at construction;
	// tests shorten it.
	IndexWait time.Duration
	// OfflineIndexWait replaces IndexWait when no peer is connected.
	// The wait buys information only from peers we can reach; with
	// none, thirty seconds of retrying learns exactly what the first
	// second did. Set at construction; tests shorten it.
	OfflineIndexWait time.Duration
	// Quiescent reports whether a root has stopped receiving changes,
	// so what is projected locally is the whole of it. Set at
	// construction to the SDK's per-object sync state; tests
	// substitute it, since an offline device never settles.
	Quiescent func(sp space.Space, objectId string) bool

	mu sync.Mutex
	// firstSeen dates each loser's first OBSERVATION, keyed
	// spaceId/rootId — warmed wherever losers are surfaced, not only
	// where they are resolved, so the grace window runs while the
	// client is deciding rather than starting over at its first
	// resolve call. Process-local: a restart restarts the clock, which
	// only ever delays a deletion.
	firstSeen map[string]time.Time
	// retrying dedups in-flight background retries per loser, so a
	// polling client cannot stack a loop per request.
	retrying map[string]struct{}
}

const (
	// DefaultGrace is the quiescence delay before a losing root may be
	// deleted.
	DefaultGrace = 5 * time.Minute
	// DefaultIndexWait bounds the registry-convergence wait of a 1-1
	// space. Short: it rides a client request, and refusing is correct
	// — the client retries.
	DefaultIndexWait = 30 * time.Second
	// DefaultOfflineIndexWait is the same wait with nobody to hear
	// from: long enough for a peer that is mid-dial to land, short
	// enough that an offline device is not stalled for nothing.
	DefaultOfflineIndexWait = 3 * time.Second

	// Retry schedule for the background path: a loser installed on
	// another device cannot be deleted until its tree has synced here,
	// which can take a while and can never happen offline.
	retryDelay    = 30 * time.Second
	retryMaxDelay = 10 * time.Minute
	retryAttempts = 6
)

// NewResolver builds a Resolver with the given quiescence delay.
func NewResolver(grace time.Duration) *Resolver {
	return &Resolver{
		Grace:            grace,
		RetryDelay:       retryDelay,
		IndexWait:        DefaultIndexWait,
		OfflineIndexWait: DefaultOfflineIndexWait,
		Quiescent:        syncQuiescent,
		firstSeen:        map[string]time.Time{},
		retrying:         map[string]struct{}{},
	}
}

// Reset forgets every loser observation and in-flight retry claim: the
// account behind the spaces is going away, so nothing recorded here
// applies to what boots next. Callers join the retry goroutines
// first; a straggler's release only deletes an absent key.
func (r *Resolver) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.firstSeen = map[string]time.Time{}
	r.retrying = map[string]struct{}{}
}

// Ensure adopts the space's existing install or creates one, reporting
// which happened.
//
// Adoption is a pure read — no registry write, so a reader or guest
// member can resolve an install they may not create.
//
// Installing needs the registry to be here first (see gate): a device
// that ensures against one it has not received reads "nothing
// installed" and mints a root competing with the one already out
// there. It is refused with ErrRegistryNotSynced for every role, a
// derived install included — a derived claim demotes a created install
// this device has not seen. In a 1-1, a DERIVED install proceeds after
// the bounded wait: its root id has no competitor to mint.
//
// createCtx runs the create-and-register section and should outlive
// the caller's request: a cancellation between minting the root and
// registering it leaves an orphan object nothing references.
//
// The winner is provisional until the space syncs. ErrRootNotLocal
// means a winner exists but its tree has not arrived, so there is no
// id worth handing back yet — except for a derived winner, which this
// device mints for itself instead of refusing.
func (r *Resolver) Ensure(ctx, createCtx context.Context, sp space.Space, inst Install) (space.Bundle, bool, error) {
	return r.ensure(ctx, createCtx, sp, inst, r.oneWait(ctx, sp), Gates{})
}

// SetupResult is one install a Setup call ensured, in order.
type SetupResult struct {
	Install   Install
	Bundle    space.Bundle
	Installed bool
}

// Gates are a caller's rules on a Setup's writes: BeforeInstall before a
// root is minted (never on adopt), BeforeHandleHeal before Ensure writes
// the request's XKey onto an existing root that lacks one.
type Gates struct {
	BeforeInstall    func(ctx context.Context, sp space.Space, inst Install) error
	BeforeHandleHeal func(ctx context.Context, sp space.Space, inst Install) error
}

// SetupError names the install a Setup call failed on. The results
// before it stand — every step is idempotent, so the caller re-runs
// the whole setup and resumes.
type SetupError struct {
	Install Install
	Err     error
}

func (e *SetupError) Error() string { return "bundle " + e.Install.Id + ": " + e.Err.Error() }
func (e *SetupError) Unwrap() error { return e.Err }

// Setup ensures an ordered list of installs — a usecase and its
// dependencies — against ONE pass of the registry gate, applying gates;
// a non-nil error stops the walk at that entry.
func (r *Resolver) Setup(ctx, createCtx context.Context, sp space.Space, installs []Install, gates Gates) ([]SetupResult, error) {
	wait := r.oneWait(ctx, sp)
	out := make([]SetupResult, 0, len(installs))
	for _, inst := range installs {
		b, installed, err := r.ensure(ctx, createCtx, sp, inst, wait, gates)
		if err != nil {
			return out, &SetupError{Install: inst, Err: err}
		}
		out = append(out, SetupResult{Install: inst, Bundle: b, Installed: installed})
	}
	return out, nil
}

// lacksXKey reports whether Ensure may write inst.XKey onto the root of
// b: a root not here yet, one without a handle, or one whose handle
// cannot be read now.
func lacksXKey(ctx context.Context, sp space.Space, inst Install, b space.Bundle, local bool) bool {
	if !local {
		return true
	}
	xkey, err := rootXKey(ctx, sp, inst, b.RootId)
	return err != nil || xkey == ""
}

// rootXKey reads the handle a bundle root carries on the surface inst
// declares.
func rootXKey(ctx context.Context, sp space.Space, inst Install, rootId string) (string, error) {
	if inst.Collection {
		info, err := sp.Collections().Get(ctx, rootId)
		return info.XKey, err
	}
	info, err := sp.Types().Get(ctx, rootId)
	return info.XKey, err
}

// oneWait memoizes the registry gate for one call: the first caller
// pays it, later ones read the verdict.
func (r *Resolver) oneWait(ctx context.Context, sp space.Space) func() error {
	var (
		once sync.Once
		err  error
	)
	return func() error {
		once.Do(func() { err = r.gate(ctx, sp) })
		return err
	}
}

// oneToOne reports whether sp is a 1-1 space.
func oneToOne(sp space.Space) bool { return sp.Info().Type == space.SpaceTypeOneToOne }

// gate reports whether the space's registry is one to act on. The
// registry rides the space index: here from creation on a space this
// device created, once it has arrived on a downloaded one, and until
// then an empty stand-in — ErrRegistryNotSynced, from a local read that
// never waits. The tech space always passes (the server opens an
// account only once its tech space was created here or has synced). A
// 1-1 never seeds its index and keeps the bounded WaitIndexSynced.
func (r *Resolver) gate(ctx context.Context, sp space.Space) error {
	if !oneToOne(sp) {
		if sp.IndexSeeded(ctx) {
			return nil
		}
		return ErrRegistryNotSynced
	}
	waitCtx, cancel := context.WithTimeout(ctx, r.waitFor(sp))
	defer cancel()
	return sp.WaitIndexSynced(waitCtx)
}

func (r *Resolver) ensure(ctx, createCtx context.Context, sp space.Space, inst Install, wait func() error,
	gates Gates) (space.Bundle, bool, error) {
	// A type-declaring request reaches the SDK's Ensure only when the
	// adopted root does not carry the declaration yet (the SDK heals
	// on its own adopt path: parts per key, properties per handle).
	// Once the declaration exists it is first-write-pinned, so
	// adoption stays the pure read the contract promises — a
	// reader/guest re-running the documented idempotent ensure must
	// not land in Ensure's write gate.
	settled := func(b space.Bundle) bool {
		missing := false
		if len(inst.RootCollections) > 0 && ((inst.Derived && b.Derived) || inst.Declares()) {
			// A collection the request gained since the install is
			// added by the SDK's adopt path — which runs for a derived
			// request over a derived install, or a declaring root.
			row, err := sp.Objects().Get(ctx, b.RootId)
			if err != nil {
				return true
			}
			have := map[string]bool{}
			direct := row.GetArray("any", "directCollections")
			if direct == nil {
				direct = row.GetArray("any", "collections")
			}
			for _, v := range direct {
				have[string(v.GetStringBytes())] = true
			}
			for _, want := range inst.RootCollections {
				if !have[want] {
					missing = true
					break
				}
			}
		}
		if !missing && len(inst.Parts) > 0 {
			defs, err := sp.Types().Parts(ctx, b.RootId)
			if err != nil {
				// A transient read error must not push the caller into
				// the SDK Ensure's write gate — adopt; the declaration
				// heals on a later ensure.
				return true
			}
			// Absent by key. A part the space removed, or one whose
			// dataset another part holds, falls through too: the SDK
			// writes nothing for it.
			missing = slices.ContainsFunc(inst.Parts, func(p space.PartDraft) bool {
				return !slices.ContainsFunc(defs, func(d space.PartDef) bool { return d.Key == p.Key })
			})
		}
		if !missing && inst.XKey != "" {
			// A handle the root lacks (an install that predates it) is
			// filled by the SDK's adopt path, like an absent property.
			xkey, err := rootXKey(ctx, sp, inst, b.RootId)
			if err != nil {
				return true
			}
			missing = xkey == ""
		}
		if !missing && len(inst.Properties) > 0 {
			props, err := sp.Types().Properties(ctx, b.RootId)
			if err != nil {
				return true
			}
			have := make(map[string]struct{}, len(props))
			for _, p := range props {
				have[p.XKey] = struct{}{}
			}
			for _, p := range inst.Properties {
				if _, ok := have[p.XKey]; !ok {
					// Absent by handle — the SDK's own rule (a definition
					// is present when its id exists, live or tombstoned,
					// or a live one carries the handle). A handle whose
					// definition was removed on purpose falls through
					// too: the SDK sees the tombstone and writes nothing,
					// so the cost is one no-op Ensure per call.
					missing = true
					break
				}
			}
		}
		if !missing {
			return true
		}
		switch sp.Info().OwnRole {
		case space.PermissionOwner, space.PermissionAdmin, space.PermissionWriter:
			return false // fall through so the SDK heals the declaration
		default:
			// A reader/guest cannot heal and must never hit the write
			// gate re-running the documented idempotent ensure.
			return true
		}
	}
	existing, adopted, err := r.tryAdopt(ctx, sp, inst)
	if err != nil || (adopted && settled(existing)) {
		return existing, false, err
	}
	if existing.RootId == "" {
		if err := r.converge(ctx, sp, inst, wait); err != nil {
			return space.Bundle{}, false, err
		}
		// After a 1-1's wait the registry may name a winner the
		// pre-read could not see.
		if existing, adopted, err = r.tryAdopt(ctx, sp, inst); err != nil || (adopted && settled(existing)) {
			return existing, false, err
		}
		// A genuine install (no winner anywhere): the caller's own
		// pre-install rules run now, after the wait and before the
		// root is minted.
		if existing.RootId == "" && gates.BeforeInstall != nil {
			if err := gates.BeforeInstall(ctx, sp, inst); err != nil {
				return space.Bundle{}, false, err
			}
		}
	}
	// An existing root reaching Ensure — an adopt that heals, a derived
	// root to materialize — takes the request's XKey where it has none.
	if existing.RootId != "" && inst.XKey != "" && gates.BeforeHandleHeal != nil && lacksXKey(ctx, sp, inst, existing, adopted) {
		if err := gates.BeforeHandleHeal(ctx, sp, inst); err != nil {
			return space.Bundle{}, false, err
		}
	}

	req := space.EnsureBundleRequest{
		Id: inst.Id, Name: inst.Name, XKey: inst.XKey,
		Parts: inst.Parts, Properties: inst.Properties,
		Layout: inst.Layout, Hidden: inst.Hidden,
		Collection: inst.Collection,
	}
	var opts []space.EnsureOption
	if inst.SystemInstall {
		opts = append(opts, space.SystemInstall())
	}
	var created string
	if inst.Derived {
		req.DerivedRoot = true
		req.RootType = inst.RootType
		req.RootCollections = inst.RootCollections
		req.RootProperties = inst.RootProperties
	} else if req.Declares() {
		// SDK-minted created root: Ensure creates the object, marks it
		// a definition with its collections and seeded values in one
		// change, and declares — the only create the tech space allows,
		// and the same shape everywhere.
		req.RootCollections = inst.RootCollections
		req.RootProperties = inst.RootProperties
	} else {
		req.NewRoot = func(ctx context.Context) (string, error) {
			rootId, err := sp.Objects().Create(ctx, space.CreateObjectOpts{
				Type:              inst.RootType,
				Collections:       inst.RootCollections,
				InitialProperties: inst.RootProperties,
			})
			created = rootId
			return rootId, err
		}
	}
	b, registered, err := sp.Bundles().Ensure(createCtx, req, opts...)
	if err != nil {
		return space.Bundle{}, false, fmt.Errorf("bundle %s: ensure: %w", inst.Id, err)
	}
	r.observe(sp, b)

	// Installed means THIS call minted the returned winner. For a
	// created root the SDK's registered bool alone is weaker — it
	// reports that this call wrote a registering change, but an
	// inbound install landing between its read and apply can leave our
	// fresh root a loser while the returned RootId is someone else's
	// winner. A derived install has no such contest, so registered is
	// the exact answer: both sides of a partition can report true for
	// the one root they share, and materializing a root someone else
	// registered reports false.
	installed := registered && created != "" && b.RootId == created
	if inst.Derived || req.Declares() {
		// Derived: registered is exact. SDK-minted created root: the
		// minted id is not observable here, so registered is the
		// answer, with the same narrow inbound-race weakness the
		// created-root comment above describes.
		installed = registered
	}
	if err := rootLocal(ctx, sp, b.RootId); err != nil {
		return b, false, err
	}
	return b, installed, nil
}

// converge runs the pre-install registry gate (memoized by the caller
// — one pass per Ensure or Setup) and decides what a closed one means
// for this install.
func (r *Resolver) converge(ctx context.Context, sp space.Space, inst Install, wait func() error) error {
	err := wait()
	if err == nil {
		return nil
	}
	if !inst.Derived || !oneToOne(sp) {
		return fmt.Errorf("bundle %s: %w", inst.Id, ErrRegistryNotSynced)
	}
	// A derived install in a 1-1 is not gated: it cannot mint a
	// competing id, and neither writer could otherwise install first.
	// Proceeding accepts demoting a created install this device has not
	// seen; the full wait is what narrows that window.
	log.Warn("installing without a converged registry",
		zap.String("bundle", inst.Id), zap.String("spaceId", sp.Id()), zap.Error(err))
	return nil
}

// waitFor is how long to hold a 1-1's convergence wait open: the full
// bound while a peer is connected — a sync node, a LAN peer or a
// global one, since a space that converges only over the relays is
// not offline — and the offline bound while none is.
// A head-sync round against nobody answers the same way every time,
// so the long wait would spend an offline device's whole deadline
// learning what its first attempt already told it — and the install
// it gates either proceeds regardless (derived) or is refused either
// way (any other).
func (r *Resolver) waitFor(sp space.Space) time.Duration {
	st := sp.SyncStatus().Space()
	if st.NetworkPeers == 0 && st.LocalPeers == 0 && st.GlobalPeers == 0 {
		return r.OfflineIndexWait
	}
	return r.IndexWait
}

// ReadGate is the registry gate for a read or an uninstall. A space
// whose index has not reached this device answers ErrRegistryNotSynced
// — nothing read from it would be true. A 1-1 answers after its bounded
// wait and reports whether the registry converged: after true absence
// is definitive, after false the caller labels the read provisional.
func (r *Resolver) ReadGate(ctx context.Context, sp space.Space) (synced bool, err error) {
	if err := r.gate(ctx, sp); err != nil {
		if oneToOne(sp) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// RegistryLocal is the registry gate for the calls that never wait
// (children, resolve): ErrRegistryNotSynced while the space's index has
// not reached this device, nil otherwise and for every 1-1.
func RegistryLocal(ctx context.Context, sp space.Space) error {
	if oneToOne(sp) || sp.IndexSeeded(ctx) {
		return nil
	}
	return ErrRegistryNotSynced
}

// tryAdopt is the pure-read half of Ensure: adopted=true when the
// space's install can be handed back as it is.
//
// An empty row means nothing is installed here and minting is still on
// the table. A winner whose tree has not arrived is normally a refusal
// — its id would reject every write — EXCEPT when it is the canonical
// derived root of a derived install: that root is this device's to
// mint, so the install path re-materializes the very same id instead
// of making the client poll for a tree it could produce itself.
func (r *Resolver) tryAdopt(ctx context.Context, sp space.Space, inst Install) (space.Bundle, bool, error) {
	b, err := r.adopt(ctx, sp, inst.Id)
	switch {
	case err == nil:
		return b, true, nil
	case errors.Is(err, ErrNotInstalled):
		return space.Bundle{}, false, nil
	case inst.Derived && b.Derived && errors.Is(err, ErrRootNotLocal):
		return b, false, nil
	default:
		return space.Bundle{}, false, err
	}
}

// adopt returns a live install without writing anything. On
// ErrRootNotLocal it still returns the row — the caller may be able to
// materialize that root itself.
func (r *Resolver) adopt(ctx context.Context, sp space.Space, bundleId string) (space.Bundle, error) {
	b, err := r.Get(ctx, sp, bundleId)
	if err != nil {
		return space.Bundle{}, err
	}
	if b.RootId == "" {
		return space.Bundle{}, ErrNotInstalled
	}
	if err := rootLocal(ctx, sp, b.RootId); err != nil {
		return b, err
	}
	return b, nil
}

// Get returns the space's registry row for the bundle id.
// ErrNotInstalled when there is none locally.
func (r *Resolver) Get(ctx context.Context, sp space.Space, bundleId string) (space.Bundle, error) {
	b, err := sp.Bundles().Get(ctx, bundleId)
	if errors.Is(err, space.ErrBundleUnknown) {
		return space.Bundle{}, fmt.Errorf("bundle %s: %w", bundleId, ErrNotInstalled)
	}
	if err != nil {
		return space.Bundle{}, fmt.Errorf("bundle %s: get: %w", bundleId, err)
	}
	r.observe(sp, b)
	return b, nil
}

// List returns every live registry row in the space.
func (r *Resolver) List(ctx context.Context, sp space.Space) ([]space.Bundle, error) {
	rows, err := sp.Bundles().List(ctx)
	if err != nil {
		return nil, fmt.Errorf("bundles: list: %w", err)
	}
	for _, b := range rows {
		r.observe(sp, b)
	}
	return rows, nil
}

// Resolve deletes one losing root, cascading to its derived children.
// The caller has already merged whatever mattered out of it — the
// server never merges, because only the client knows what its content
// means.
//
// Verdicts that cannot change come first: a target that is the current
// winner or was never claimed is ErrBundleNotLoser, and a claimed root
// no longer listed as a loser is already gone, so the call is
// idempotent. What remains is timing — ErrLoserNotReady while the
// loser is still arriving, since a client cannot have merged content
// that has not landed.
func (r *Resolver) Resolve(ctx context.Context, sp space.Space, bundleId, loserRootId string) error {
	b, err := r.Get(ctx, sp, bundleId)
	if err != nil {
		return err
	}
	if loserRootId == b.RootId || !slices.Contains(b.Roots, loserRootId) {
		return fmt.Errorf("bundle %s: %s: %w", bundleId, loserRootId, space.ErrBundleNotLoser)
	}
	if !slices.Contains(b.Losers, loserRootId) {
		r.forget(sp, loserRootId)
		return nil // already resolved
	}
	if !r.ready(sp, loserRootId) {
		return ErrLoserNotReady
	}
	if err := sp.Bundles().ResolveLoser(ctx, bundleId, loserRootId); err != nil {
		if errors.Is(err, space.ErrLoserNotSynced) {
			return ErrLoserNotReady
		}
		return fmt.Errorf("bundle %s: resolve %s: %w", bundleId, loserRootId, err)
	}
	r.forget(sp, loserRootId)
	return nil
}

// Uninstall runs the SDK's, which refuses before the first delete
// while a tree is not local, then forgets the swept roots off the raw
// row (the live reads skip a row whose winner is dead).
func (r *Resolver) Uninstall(ctx context.Context, sp space.Space, bundleId string) error {
	if err := sp.Bundles().Uninstall(ctx, bundleId); err != nil {
		if errors.Is(err, space.ErrBundleUnknown) {
			return fmt.Errorf("bundle %s: %w", bundleId, ErrNotInstalled)
		}
		return fmt.Errorf("bundle %s: uninstall: %w", bundleId, err)
	}
	// Bookkeeping only: the install is gone whatever this read says,
	// and a caller that hung up after the sweep must not skip it.
	roots, err := Roots(context.WithoutCancel(ctx), sp, bundleId)
	if err != nil {
		log.Warn("uninstalled bundle keeps its loser observations",
			zap.String("bundle", bundleId), zap.String("spaceId", sp.Id()), zap.Error(err))
		return nil
	}
	for id := range roots {
		r.forget(sp, id)
	}
	return nil
}

// Roots reads every root ever claimed for a bundle id straight off the
// registry row — the raw `roots` set, which the typed Bundles().Get
// hides behind its live-winner verdict. Empty for a bundle never
// registered.
func Roots(ctx context.Context, sp space.Space, bundleId string) (map[string]bool, error) {
	row, err := sp.Query(sp.SpaceIndexObjectId(), "bundles").
		Filter(query.Key{Path: []string{"id"}, Filter: query.NewComp(query.CompOpEq, bundleId)}).
		One(ctx)
	if errors.Is(err, space.ErrNotFound) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	roots := map[string]bool{}
	for _, v := range row.GetArray("roots") {
		roots[string(v.GetStringBytes())] = true
	}
	if id := string(row.GetStringBytes("rootId")); id != "" {
		roots[id] = true
	}
	return roots, nil
}

// ResolveRetry keeps trying one loser with backoff, for the window a
// client has already asked for: the merge decision was made, only the
// timing is missing. Blocking — callers own the goroutine, and must
// pass a context that outlives the request that triggered it. At most
// one loop per loser; dropped on restart, and the client's retry
// re-arms it.
func (r *Resolver) ResolveRetry(ctx context.Context, sp space.Space, bundleId, loserRootId string) {
	key := sp.Id() + "/" + bundleId + "/" + loserRootId
	if !r.claimRetry(key) {
		return
	}
	defer r.releaseRetry(key)

	delay := r.RetryDelay
	for range retryAttempts {
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, retryMaxDelay)

		err := r.Resolve(ctx, sp, bundleId, loserRootId)
		switch {
		case err == nil,
			// Verdicts retrying cannot change.
			errors.Is(err, space.ErrBundleNotLoser),
			errors.Is(err, ErrNotInstalled):
			return
		}
		log.Warn("loser resolution deferred",
			zap.String("bundle", bundleId), zap.String("spaceId", sp.Id()),
			zap.String("root", loserRootId), zap.Error(err))
	}
}

// observe dates every loser the row carries, so the quiescence window
// runs from when the conflict became visible rather than from the
// client's first resolve attempt.
func (r *Resolver) observe(sp space.Space, b space.Bundle) {
	if len(b.Losers) == 0 {
		return
	}
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, loser := range b.Losers {
		key := sp.Id() + "/" + loser
		if _, ok := r.firstSeen[key]; !ok {
			r.firstSeen[key] = now
		}
	}
}

// ready reports whether a losing root has settled enough for its local
// state to be the whole of it: fully synced per the SDK, and observed
// for at least Grace.
func (r *Resolver) ready(sp space.Space, loserRootId string) bool {
	key := sp.Id() + "/" + loserRootId
	r.mu.Lock()
	first, ok := r.firstSeen[key]
	if !ok {
		first = time.Now()
		r.firstSeen[key] = first
	}
	r.mu.Unlock()
	return time.Since(first) >= r.Grace && r.Quiescent(sp, loserRootId)
}

// forget drops a resolved loser's observation, so the map does not
// grow with roots that no longer exist.
func (r *Resolver) forget(sp space.Space, loserRootId string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.firstSeen, sp.Id()+"/"+loserRootId)
}

func (r *Resolver) claimRetry(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, running := r.retrying[key]; running {
		return false
	}
	r.retrying[key] = struct{}{}
	return true
}

func (r *Resolver) releaseRetry(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.retrying, key)
}

// syncQuiescent is the default Quiescent probe. Only an explicit
// "synced" counts: the SDK reports unknown for a tree that has never
// produced a status hook — which is exactly the state after a restart,
// and the state of a tree that has not arrived — so treating unknown
// as settled would license deleting a loser whose content nobody here
// has ever seen.
func syncQuiescent(sp space.Space, objectId string) bool {
	return sp.SyncStatus().Object(objectId).State == space.SyncStateSynced
}

// rootLocal reports whether the root object's tree has been projected
// on this device. The SDK stamps `any.name` on every registered root,
// so a local root always has an objects row; a root registered by
// another device has none until its tree arrives. One primary-key
// read, available on the tech handle too.
func rootLocal(ctx context.Context, sp space.Space, rootId string) error {
	if _, err := sp.Objects().Get(ctx, rootId); err != nil {
		if errors.Is(err, space.ErrNotFound) {
			return ErrRootNotLocal
		}
		return fmt.Errorf("bundle root probe: %w", err)
	}
	return nil
}

// Child derives one setup object under a bundle root. Deterministic
// per (space, root, seed): every device derives the same id from the
// winner, opens it immediately and lets the content sync in. Deleting
// the root cascade-deletes it.
//
// A DERIVED root cannot be a parent — any-sync rejects a derived
// object as a ParentId — so a derived install's children hang off it
// by seed instead, with the root id folded in. They converge just as
// well (the root id is canonical), and the cascade the parent binding
// buys is moot on a root that can never be deleted.
//
// Seeds are permanent — bump the version suffix for a successor object
// rather than reusing one.
func Child(ctx context.Context, sp space.Space, b space.Bundle, seed, typeId string, collections ...string) (string, error) {
	if b.RootId == "" {
		return "", fmt.Errorf("bundles: child %q: empty root id", seed)
	}
	opts := space.DeriveObjectOpts{
		Seed:        []byte(seed),
		ParentId:    b.RootId,
		Type:        typeId,
		Collections: collections,
	}
	if b.Derived {
		opts = space.DeriveObjectOpts{
			Seed:        []byte(b.RootId + "/" + seed),
			Type:        typeId,
			Collections: collections,
		}
	}
	objectId, err := sp.Objects().Derive(ctx, opts)
	if err != nil {
		return "", fmt.Errorf("bundles: derive child %q: %w", seed, err)
	}
	return objectId, nil
}
