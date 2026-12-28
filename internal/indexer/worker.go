package indexer

import (
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/anyproto/any-sync/app/logger"
	"go.uber.org/zap"

	"github.com/anyproto/any-store/v2/anyenc"
	"github.com/anyproto/any-store/v2/query"

	"github.com/anyproto/any-sync-sdk/space"

	"github.com/anyproto/any/internal/index"
)

// spaceWorker drives one space's two pipelines:
//   - advance loop (FTS path): change feed → chunkers → store, cursor-
//     driven. Near-instantaneous — never calls the embedder.
//   - embed loop (vector path): drains `pending` docs in batches. Runs
//     in parallel so embedder latency can't delay the cursor.
type spaceWorker struct {
	ix *Indexer
	sp space.Space

	// generation is the SDK store epoch this worker's cursor belongs to,
	// resolved once at start (alignIndex) and persisted with every cursor
	// write.
	generation string

	// dirty coalesces change notifications (cap 1, non-blocking sends):
	// the subscribe callback runs synchronously on the SDK apply path
	// and must not block. Lost signals are harmless — advance is
	// cursor-driven, the next signal or boot align catches up.
	dirty chan struct{}
	// embedCh nudges the embed loop after an advance landed pending
	// docs, which fresh names; the PendingEvery ticker is the
	// retry/catch-up path.
	embedCh chan struct{}
	fresh   freshDocs

	ctx       context.Context
	cancel    context.CancelFunc
	cancelSub func()

	// builds are the open reports of the SDK's index builds in this
	// space, by dataset (onIndexBuild).
	cancelBuilds func()
	buildMu      sync.Mutex
	builds       map[string]*procReporter
	buildsClosed bool

	// linksStamped: the cursor row already carries the link sink's
	// layout stamp (written once per worker after the first landed
	// page, or by the backfill).
	linksStamped bool
	// linksBackfillFailed: this start's backfill did not finish. The
	// stamp stays behind so the next start retries; an advance must not
	// stamp over it.
	linksBackfillFailed bool

	// noKey are the objects the advance passed over for a missing read
	// key (Store.PassedOver), loaded by the first advance.
	noKey map[string]struct{}
}

func newSpaceWorker(ix *Indexer, sp space.Space) *spaceWorker {
	return &spaceWorker{
		ix:      ix,
		sp:      sp,
		dirty:   make(chan struct{}, 1),
		embedCh: make(chan struct{}, 1),
	}
}

func (w *spaceWorker) open(ctx context.Context) {
	w.ctx, w.cancel = context.WithCancel(w.ix.ctx)
	w.alignIndex(ctx)
}

// start subscribes to the space and launches the loops. After open: the
// alignment can drop this space's index, and the embed loop caches the
// space collection handle — a drop racing it would put a dropped handle
// back in the cache.
func (w *spaceWorker) start() {
	w.cancelSub = w.sp.Changes().Subscribe(func(space.ObjectChange) {
		select {
		case w.dirty <- struct{}{}:
		default:
		}
	})
	w.cancelBuilds = w.sp.Types().SubscribeIndexBuilds(w.onIndexBuild)
	w.ix.wg.Add(1)
	go w.advanceLoop()
	if w.ix.HasEmbedder() {
		w.ix.wg.Add(1)
		go w.embedLoop()
	}
}

// alignIndex decides, once per worker, whether the persisted index still
// describes the SDK store it was built from, and starts over when it
// does not.
//
// Two triggers, both from the SDK's ChangeIndexAPI contract:
//
//   - the per-space Generation changed — the SDK store was rebuilt from
//     scratch and the applySeq axis restarted at zero;
//   - the stored cursor sits past MaxApplySeq — an older sdk.db was
//     restored from backup under a cursor that ran ahead of it.
//
// Either way the cursor names a position the feed will never report
// again: ChangedSince returns nothing, forever, with no error, and the
// index silently stops updating. Dropping the space's docs and
// restarting at zero is the only recovery.
//
// Best-effort: a read that fails leaves the cursor alone (freezing the
// index over a transient error would be worse than the drift), and the
// next boot re-checks. The worker then advances with no epoch in hand —
// Store.SetCursor merges, so the stamp on record survives and the next
// boot can still detect a rebuild.
func (w *spaceWorker) alignIndex(ctx context.Context) {
	spaceId := w.sp.Id()
	warn := func(msg string, err error) {
		if ctx.Err() == nil { // a removal or Close that ends the open is not a failure
			w.ix.lg.Warn(msg, zap.String("spaceId", spaceId), zap.Error(err))
		}
	}
	cursor, storedGen, err := w.ix.store.Cursor(ctx, spaceId)
	if err != nil {
		warn("read index cursor", err)
		return
	}
	w.generation = storedGen
	gen, err := w.sp.Changes().Generation(ctx)
	if err != nil {
		warn("read space generation", err)
		return
	}
	if gen != "" {
		w.generation = gen
	}
	reason := ""
	switch {
	case gen != "" && storedGen != "" && storedGen != gen:
		reason = "sdk store was rebuilt"
	case cursor > 0:
		max, mErr := w.sp.Changes().MaxApplySeq(ctx)
		if mErr != nil {
			warn("read max applySeq", mErr)
			return
		}
		if cursor > max {
			reason = "cursor past the sdk store's axis"
		}
	}
	if reason == "" {
		if cursor > 0 && storedGen == "" && gen != "" {
			// A cursor from before generation tracking: stamp the epoch
			// now rather than at the next change, so the row describes
			// itself even on a space that never changes again.
			if err := w.ix.store.SetCursor(ctx, spaceId, cursor, gen); err != nil {
				warn("stamp index generation", err)
			}
		}
		return
	}
	w.ix.lg.Info("reindexing space", zap.String("spaceId", spaceId), zap.String("reason", reason),
		zap.Uint64("cursor", cursor), zap.String("was", storedGen), zap.String("now", gen))
	if err := w.ix.store.DropSpace(ctx, spaceId); err != nil {
		warn("drop space index", err)
		return
	}
	if err := w.ix.store.SetCursor(ctx, spaceId, 0, w.generation); err != nil {
		warn("reset index cursor", err)
	}
}

// Close stops the worker; the workers cache calls it.
func (w *spaceWorker) Close() error {
	w.stop()
	return nil
}

func (w *spaceWorker) stop() {
	if w.cancelSub != nil {
		w.cancelSub()
	}
	if w.cancelBuilds != nil {
		w.cancelBuilds()
	}
	if w.cancel != nil {
		w.cancel()
	}
	w.closeBuildReports()
}

// closeBuildReports ends the report of every build still running when
// the worker stops — its terminal event no longer reaches this worker
// — and refuses later ones.
func (w *spaceWorker) closeBuildReports() {
	w.buildMu.Lock()
	open := w.builds
	w.builds = nil
	w.buildsClosed = true
	w.buildMu.Unlock()
	ctx := w.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	for _, rep := range open {
		rep.finish(ctx, context.Canceled)
	}
}

// onIndexBuild reports the SDK's build of a shared dataset's declared
// indexes on the process view: announced when the build starts, one
// terminal when it ends. Runs on the SDK's build worker.
func (w *spaceWorker) onIndexBuild(ev space.IndexBuild) {
	w.buildMu.Lock()
	defer w.buildMu.Unlock()
	if w.buildsClosed {
		return
	}
	switch ev.Phase {
	case space.IndexBuildStarted:
		rep := newProcReporter(w.ix.opts.OnProcess,
			ProcessUpdate{Kind: ProcessKindDatasetIndex, SpaceId: w.sp.Id(), Name: ev.Dataset}, -1)
		if w.builds == nil {
			w.builds = make(map[string]*procReporter)
		}
		w.builds[ev.Dataset] = rep
		rep.begin()
	case space.IndexBuildDone, space.IndexBuildFailed:
		if rep := w.builds[ev.Dataset]; rep != nil {
			delete(w.builds, ev.Dataset)
			rep.finish(w.ctx, ev.Err)
		}
	}
}

// advanceLoop: cold align at spawn, then debounced advances on dirty
// signals, with backoff-retry on failure (the cursor only moves past
// applied batches, so a retry resumes exactly where it failed).
func (w *spaceWorker) advanceLoop() {
	defer w.ix.wg.Done()
	// The space's collection is opened first — here, off the boot path
	// and outside the indexer lock — so an index that predates the
	// full-text layout is rewritten on this goroutine right after boot
	// (Store.upgradeFTS), never on a request's: a search on the space
	// answers not-ready until the rewrite commits. Then a db whose edges
	// predate the link sink's layout is backfilled, for the same reason,
	// and docs an embedder-less run left without a vector are queued.
	w.openIndex(w.ctx)
	w.backfillLinks(w.ctx)
	w.backfillPending(w.ctx)
	w.runAdvance()
	for {
		select {
		case <-w.ctx.Done():
			return
		case <-w.dirty:
		}
		select {
		case <-w.ctx.Done():
			return
		case <-time.After(w.ix.opts.Debounce):
		}
		// Coalesce signals that arrived during the debounce window.
		select {
		case <-w.dirty:
		default:
		}
		w.runAdvance()
	}
}

func (w *spaceWorker) runAdvance() {
	for {
		err := w.advance(w.ctx)
		if err == nil || w.ctx.Err() != nil {
			return
		}
		w.ix.lg.Warn("advance failed, retrying", zap.String("spaceId", w.sp.Id()), zap.Error(err))
		select {
		case <-w.ctx.Done():
			return
		case <-time.After(w.ix.opts.RetryBackoff):
		}
	}
}

// freshDocsMax is how many newly pending docs a worker names for its
// drain between two looks of it.
const freshDocsMax = 1024

// freshDocs names the docs that went pending since the embed drain last
// took them: a drain that has left texts behind embeds these out of
// turn, without sending the ones it left again.
type freshDocs struct {
	mu  sync.Mutex
	ids []string
}

// add names docs that went pending. None named, or more than it holds:
// it names none, and those docs wait for the cursor or the next pass.
func (f *freshDocs) add(ids []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(ids) == 0 || len(f.ids)+len(ids) > freshDocsMax {
		f.ids = nil
		return
	}
	f.ids = append(f.ids, ids...)
}

// take removes and returns up to n of the docs.
func (f *freshDocs) take(n int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	n = min(n, len(f.ids))
	ids := f.ids[:n:n]
	f.ids = f.ids[n:]
	return ids
}

// any reports whether docs are named.
func (f *freshDocs) any() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.ids) > 0
}

func (f *freshDocs) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ids = nil
}

// nudgeEmbed tells the embed loop that docs went pending: the ones
// named, or some nobody listed.
func (w *spaceWorker) nudgeEmbed(ids []string) {
	w.fresh.add(ids)
	select {
	case w.embedCh <- struct{}{}:
	default:
	}
}

// embedLoop drains pending docs on nudges from advance and on the
// periodic tick (which also retries after embedder failures). A drain
// that finds work before Options.EmbedStartDelay has passed waits for
// it, and has the embedder prepare meanwhile.
func (w *spaceWorker) embedLoop() {
	defer w.ix.wg.Done()
	drain := func() {
		if err := w.drainPending(w.ctx); err != nil && w.ctx.Err() == nil {
			w.ix.lg.Warn("embed pending failed, will retry on tick", zap.String("spaceId", w.sp.Id()), zap.Error(err))
		}
	}
	// Nothing nudges the loop for what was pending before it started. A
	// drain waits out the start delay itself.
	drain()
	ticker := time.NewTicker(w.ix.opts.PendingEvery)
	defer ticker.Stop()
	for {
		select {
		case <-w.ctx.Done():
			return
		case <-w.embedCh:
		case <-ticker.C:
		}
		drain()
	}
}

// advance wraps advancePages with fts-process reporting through the
// shared procReporter: elapsed-work gate (AnnounceAfter), mid-page
// heartbeat (a single heavy page must not staleness-expire the row),
// one terminal. Total is unknown — the change feed has no backlog
// count.
func (w *spaceWorker) advance(ctx context.Context) error {
	rep := newProcReporter(w.ix.opts.OnProcess,
		ProcessUpdate{Kind: ProcessKindFTS, SpaceId: w.sp.Id()}, w.ix.opts.AnnounceAfter)
	var processed int64
	err := w.advancePages(ctx, rep.begin, func(n int) {
		processed += int64(n)
		rep.progress(processed, -1, "")
	})
	rep.finish(ctx, err)
	return err
}

// advancePages is the single cursor-driven operation: stream everything
// past the cursor through the chunkers and land it in the store, page
// by page. Never touches the embedder — text-bearing docs land as
// pending. onWork is called once when the first non-empty page is
// fetched (before chunking it); progress after each landed page with
// the page's change count.
func (w *spaceWorker) advancePages(ctx context.Context, onWork func(), progress func(n int)) error {
	spaceId := w.sp.Id()
	cursor, _, err := w.ix.store.Cursor(ctx, spaceId)
	if err != nil {
		return err
	}
	if w.noKey == nil {
		if w.noKey, err = w.ix.store.PassedOver(ctx, spaceId); err != nil {
			return err
		}
	}
	for {
		changes, err := w.sp.Changes().ChangedSince(ctx, cursor, w.ix.opts.BatchLimit)
		if err != nil {
			return err
		}
		if len(changes) == 0 {
			return nil
		}
		if onWork != nil {
			onWork()
			onWork = nil
		}

		// Deleted is the only eviction signal for an object — its
		// projection is purged, nothing re-streams (space.ChangeIndexAPI).
		// Collected page-wide first so a same-page content change never
		// chunks an object past its eviction.
		deleted := map[string]struct{}{}
		for _, ch := range changes {
			if ch.Deleted {
				deleted[ch.ObjectId] = struct{}{}
			}
		}

		// Dedup object ids; ChangedSince is ascending, so the last
		// element carries the page's max ApplySeq.
		seen := map[string]bool{}
		var page pageOps
		// Objects this page passes over, and passed-over ones it settles.
		var passed, settled []string
		for _, ch := range changes {
			if seen[ch.ObjectId] {
				continue
			}
			seen[ch.ObjectId] = true
			_, wasPassed := w.noKey[ch.ObjectId]
			if _, del := deleted[ch.ObjectId]; del {
				page.prefixDels = append(page.prefixDels, ch.ObjectId+":")
				if wasPassed {
					settled = append(settled, ch.ObjectId)
				}
				continue
			}
			// The cursor is past changes of a passed-over object that
			// were never read: all of its records are read.
			from := objectRead{since: cursor, stored: cursor > 0}
			if wasPassed {
				from.since = 0
			}
			mark := page.mark()
			err := w.collectObject(ctx, ch.ObjectId, from, &page)
			switch {
			case err == nil:
				if wasPassed {
					settled = append(settled, ch.ObjectId)
				}
			case !errors.Is(err, space.ErrNoReadKey):
				return err
			default:
				// No retry reads the object before its key arrives; the
				// SDK names it in the feed again once it can.
				page.rewind(mark)
				if !wasPassed {
					passed = append(passed, ch.ObjectId)
					w.ix.lg.Warn("object has no read key on this device; not indexed until it does",
						zap.String("spaceId", spaceId), zap.String("objectId", ch.ObjectId), zap.Error(err))
				}
			}
		}

		touched, marked, err := w.ix.store.ApplyPageMarked(ctx, spaceId, page.ups, page.dels, page.prefixDels, page.textPrefixDels, &page.links)
		if err != nil {
			return err
		}
		if len(touched) > 0 && w.ix.opts.OnLinks != nil {
			w.ix.opts.OnLinks(spaceId, touched)
		}
		// Before the cursor: it must not pass an object unrecorded.
		if err := w.ix.store.SetPassedOver(ctx, spaceId, passed, settled); err != nil {
			return err
		}
		for _, id := range passed {
			w.noKey[id] = struct{}{}
		}
		for _, id := range settled {
			delete(w.noKey, id)
		}
		cursor = changes[len(changes)-1].ApplySeq
		if err := w.ix.store.AdvanceCursor(ctx, spaceId, cursor, w.generation); err != nil {
			return err
		}
		if !w.linksStamped && !w.linksBackfillFailed {
			// Edges written by an advance are on the current layout:
			// stamp once so a restart never backfills this space.
			if err := w.ix.store.StampLinksVersion(ctx, spaceId); err != nil {
				return err
			}
			w.linksStamped = true
		}
		progress(len(changes))
		if w.ix.HasEmbedder() && len(marked) > 0 {
			w.nudgeEmbed(marked)
		}
		if len(changes) < w.ix.opts.BatchLimit {
			return nil
		}
	}
}

// pageOps accumulates one advance page: upserts, record-level deletes
// (full doc ids), and structural prefix deletes (':'-terminated id
// prefixes — whole object or whole objectId+dataset). All applied in
// one transaction, so eviction rides the same applySeq window as content.
type pageOps struct {
	ups        []DocUpsert
	dels       []string
	prefixDels []string
	// textPrefixDels evict text docs only — a runtime dataset that
	// lost its search mapping but keeps link fields.
	textPrefixDels []string
	// links are the page's edge changes (links_store.go), already
	// diffed per object against the store (diffLinks); the structural
	// prefixDels above evict edges too.
	links LinkOps
}

func (p *pageOps) mark() pageMark {
	return pageMark{
		ups: len(p.ups), dels: len(p.dels), prefixDels: len(p.prefixDels), textPrefixDels: len(p.textPrefixDels),
		linkUps: len(p.links.Ups), linkDels: len(p.links.Dels), linkTouched: len(p.links.Touched),
	}
}

// rewind drops what was added after m.
func (p *pageOps) rewind(m pageMark) {
	p.ups, p.dels = p.ups[:m.ups], p.dels[:m.dels]
	p.prefixDels, p.textPrefixDels = p.prefixDels[:m.prefixDels], p.textPrefixDels[:m.textPrefixDels]
	p.links.Ups, p.links.Seqs = p.links.Ups[:m.linkUps], p.links.Seqs[:m.linkUps]
	p.links.Dels, p.links.Touched = p.links.Dels[:m.linkDels], p.links.Touched[:m.linkTouched]
}

// pageMark is how far each list of a pageOps is filled.
type pageMark struct {
	ups, dels, prefixDels, textPrefixDels int
	linkUps, linkDels, linkTouched        int
}

// objectLinks accumulates one object's edges as its chunkers report
// them, with the scopes each report replaces: a streaming entry
// replaces its record's edges, a reconciled set a whole collection's.
// diffLinks turns it into exact page ops.
type objectLinks struct {
	edges  map[string]linkUp // doc id → edge
	scopes []string          // ':'-terminated prefixes whose stored edges are authoritative-replaced
}

type linkUp struct {
	entry index.LinkEntry
	seq   uint64
}

func (o *objectLinks) add(e index.LinkEntry, seq uint64) {
	if o.edges == nil {
		o.edges = map[string]linkUp{}
	}
	o.edges[linkDocId(e)] = linkUp{entry: e, seq: seq}
}

// objectRead says which records of an object a page reads: those
// stamped after since, diffed against the object's stored docs and
// edges when the index may hold some.
type objectRead struct {
	since  uint64
	stored bool
}

// collectObject gathers one live object's page ops, derived from the
// shared objects row inside the same ChangedSince window:
//   - gated chunkers whose type the object does not have → dataset
//     prefix delete (covers a retype; idempotent — one btree seek when
//     already empty);
//   - everything else → the chunkers' entries.
//
// Object deletion never reaches this path — advance evicts on
// ObjectChange.Deleted before chunking; the tombstoned-row check below
// only catches a delete racing the row read.
func (w *spaceWorker) collectObject(ctx context.Context, objectId string, from objectRead, page *pageOps) error {
	row, err := w.objectRow(ctx, objectId)
	if err != nil {
		return err
	}
	if row != nil && index.IsDeleted(row) {
		page.prefixDels = append(page.prefixDels, objectId+":")
		return nil
	}
	attached := typeSet(row)
	if attached[index.MetaTypeLabel] || attached[index.MetaCollectionLabel] {
		// A definition object changed — a property was added, patched
		// or removed. The chunkers' catalog snapshots must see it before
		// the values written right after it (same page or the next)
		// are extracted, or those values wait for the snapshot's TTL
		// and a later write. Type objects precede their values in the
		// feed (the SDK parks a value whose definition has not applied).
		for _, ch := range w.ix.reg.All() {
			if inv, ok := ch.(index.CatalogInvalidator); ok {
				inv.Invalidate(w.sp.Id())
			}
		}
	}
	var links objectLinks
	for _, ch := range w.ix.reg.All() {
		if dyn, ok := ch.(index.DynamicChunker); ok {
			// Runtime datasets: per-dataset eviction names come from the
			// chunker (detached owning type, retired definitions); the
			// chunker self-gates streaming, so an evicted dataset is
			// never also upserted in this page. Same-tx prefix deletes
			// keep eviction applySeq-consistent, like the static gate.
			evict, err := dyn.EvictDatasets(ctx, w.sp, attached)
			if err != nil {
				return err
			}
			for _, ds := range evict {
				page.prefixDels = append(page.prefixDels, objectId+":"+ds+":")
			}
			if te, ok := ch.(index.TextEvictor); ok {
				// Datasets that keep their edges but lost their text
				// mapping: text docs go, edges follow the diff below.
				for _, ds := range te.EvictText(ctx, w.sp, attached) {
					page.textPrefixDels = append(page.textPrefixDels, objectId+":"+ds+":")
				}
			}
		} else if tid := ch.TypeId(); tid != "" && !attached[tid] {
			page.prefixDels = append(page.prefixDels, objectId+":"+ch.Dataset()+":")
			continue
		}
		var err error
		if mr, ok := ch.(index.MultiReconciler); ok && mr.Reconciles() {
			err = w.reconcileMulti(ctx, mr, objectId, from.since, page, &links)
		} else if rc, ok := ch.(index.Reconciler); ok {
			err = w.reconcile(ctx, rc, objectId, from.since, page, &links)
		} else {
			err = w.streamChunks(ctx, ch, objectId, from, page, &links)
		}
		if err != nil {
			// The object may have been deleted between the row read and
			// the dataset read (tree gone). Re-check before failing.
			if row2, derr := w.objectRow(ctx, objectId); derr == nil && row2 != nil && index.IsDeleted(row2) {
				page.prefixDels = append(page.prefixDels, objectId+":")
				return nil
			}
			return err
		}
	}
	return w.diffLinks(ctx, objectId, from.stored, &links, page)
}

// diffLinks turns an object's reported edges into exact page ops: the
// stored edge ids under the object are read once, every stored id
// inside a replaced scope that the records no longer produce is
// deleted, every produced id not stored is written, and only the
// liveness keys on either side are reported. Unchanged edges cost
// nothing — no rewrite, no signal. On the cold cursor nothing is
// stored, so the read is skipped.
func (w *spaceWorker) diffLinks(ctx context.Context, objectId string, haveStored bool, links *objectLinks, page *pageOps) error {
	if len(links.scopes) == 0 && len(links.edges) == 0 {
		return nil
	}
	var stored map[string]StoredLink
	if haveStored {
		var err error
		if stored, err = w.ix.store.LinkIds(ctx, w.sp.Id(), objectId+":"); err != nil {
			return err
		}
	}
	touched := map[string]struct{}{}
	for id, st := range stored {
		if _, keep := links.edges[id]; keep {
			continue
		}
		inScope := false
		for _, p := range links.scopes {
			if strings.HasPrefix(id, p) {
				inScope = true
				break
			}
		}
		if !inScope {
			continue
		}
		page.links.Dels = append(page.links.Dels, id)
		touched[st.Key] = struct{}{}
	}
	for id, up := range links.edges {
		if _, have := stored[id]; have {
			continue
		}
		page.links.Ups = append(page.links.Ups, up.entry)
		page.links.Seqs = append(page.links.Seqs, up.seq)
		touched[linkTargetKey(up.entry.Target)] = struct{}{}
	}
	for k := range touched {
		page.links.Touched = append(page.links.Touched, k)
	}
	return nil
}

// reconcile runs a coalescing chunker (multi-record index unit, e.g.
// editor windows) and diffs its full doc set against what is stored, by
// content hash: vanished docs are deleted, new/changed docs upserted,
// unchanged docs left alone — so their vectors survive and are not
// re-embedded. This is what keeps an edit/append from re-embedding the
// whole object (chunker-hybrid-search-report § 9.5).
func (w *spaceWorker) reconcile(ctx context.Context, rc index.Reconciler, objectId string, cursor uint64, page *pageOps, links *objectLinks) error {
	entries, err := rc.Reconcile(ctx, w.sp, objectId, cursor)
	if err != nil {
		return err
	}
	stored, err := w.ix.store.DocHashes(ctx, w.sp.Id(), objectId+":"+rc.Dataset()+":")
	if err != nil {
		return err
	}
	w.plan(entries, stored, objectId, rc.Dataset(), page)
	planLinks(entries, objectId, rc.Dataset(), true, links)
	return nil
}

// reconcileMulti is reconcile for a module chunker spanning several
// collections: one stored-hash diff per active collection, keyed by the
// real collection name the entries carry.
func (w *spaceWorker) reconcileMulti(ctx context.Context, mr index.MultiReconciler, objectId string, cursor uint64, page *pageOps, links *objectLinks) error {
	sets, err := mr.ReconcileAll(ctx, w.sp, objectId, cursor)
	if err != nil {
		return err
	}
	for coll, entries := range sets {
		stored, err := w.ix.store.DocHashes(ctx, w.sp.Id(), objectId+":"+coll+":")
		if err != nil {
			return err
		}
		w.plan(entries, stored, objectId, coll, page)
		planLinks(entries, objectId, coll, true, links)
	}
	return nil
}

// planDocs turns chunker entries into page ops against the stored
// id→hash map covering every doc the entries could own: each entry
// expands to its chunk docs (expandEntry); a chunk whose stored hash
// matches is left alone (its vector survives), a changed or new one is
// upserted, and every stored id the entries no longer produce — a
// vanished doc, a record that now splits into fewer chunks, or an
// entry with empty Data — is deleted. Base ids of empty-Data entries
// are always deleted (the store's range delete covers chunks that
// stored may not list).
func planDocs(entries []index.IndexEntry, stored map[string]string, chunkRunes int, page *pageOps) (unindexable []string) {
	seen := make(map[string]bool, len(entries))
	var gone map[string]bool // bases whose range delete already covers their chunks
	for _, e := range entries {
		if !indexableId(e.RecordId) || !indexableId(e.Dataset) {
			unindexable = append(unindexable, e.Dataset+":"+e.RecordId)
			continue
		}
		base := docId(e.ObjectId, e.Dataset, e.RecordId)
		if e.Data == "" {
			page.dels = append(page.dels, base)
			if gone == nil {
				gone = map[string]bool{}
			}
			gone[base] = true
			continue
		}
		for _, up := range expandEntry(e, chunkRunes) {
			id := chunkDocId(base, up.Chunk)
			seen[id] = true
			if h, ok := stored[id]; ok && h == docHash(up.Entry.Data, up.Entry.Title) {
				continue // unchanged — keep the stored doc and its vector
			}
			page.ups = append(page.ups, up)
		}
	}
	for id := range stored {
		if seen[id] || gone[recordBase(id)] {
			continue
		}
		page.dels = append(page.dels, id) // vanished
	}
	return unindexable
}

// planLinks folds the entries' edges into the object's accumulator
// with the scope each report replaces: streaming shape (full=false),
// every entry's record — a record that now links nothing, or a
// tombstone (no Links), drops its edges; reconciled shape (full=true),
// the whole collection — even when the set is empty, which is exactly
// a collection whose last linked record was deleted. Entries whose ids
// carry a control byte are skipped like their text docs.
func planLinks(entries []index.IndexEntry, objectId, dataset string, full bool, links *objectLinks) {
	if full {
		links.scopes = append(links.scopes, objectId+":"+dataset+":")
	}
	for _, e := range entries {
		if !indexableId(e.RecordId) || !indexableId(e.Dataset) {
			continue
		}
		if !full {
			links.scopes = append(links.scopes, linkRecordPrefix(e.ObjectId, e.Dataset, e.RecordId))
		}
		for _, l := range e.Links {
			if !indexableId(l.RecordId) || !indexableId(l.Dataset) {
				continue
			}
			links.add(l, e.ApplySeq)
		}
	}
}

// indexableId rejects a doc-id component carrying a control byte. Chunk
// ids are the base id plus U+001F and a number, and a record's docs are
// the range [base, base+U+0020) — a component containing either byte
// would collide with a neighbour's chunk docs and make a record-level
// delete reach into it.
//
// It guards the DATASET as well as the record id: a name is only checked
// against a small deny-set (empty, `_` prefix, `.`/`/`/`:`, reserved
// names), so `a<U+001F>b` is a legal runtime dataset name and puts the
// separator one component earlier — same collision, same consequence.
// Record ids are auto CIDs or match a pattern that is client-supplied
// and validated only for compilation. Neither is checked for this, so
// the invariant is enforced here rather than assumed.
func indexableId(part string) bool {
	for i := 0; i < len(part); i++ {
		if part[i] < 0x20 {
			return false
		}
	}
	return true
}

// plan runs planDocs and reports what it had to skip, naming the first
// offender (quoted, so the control byte is visible) — a count alone
// leaves an operator with nothing to search for. One line per (object,
// dataset) page, and it repeats: the cause is a declared id pattern or
// dataset name that admits control bytes, so it persists until the
// declaration changes.
func (w *spaceWorker) plan(entries []index.IndexEntry, stored map[string]string, objectId, dataset string, page *pageOps) {
	if skipped := planDocs(entries, stored, w.ix.opts.ChunkRunes, page); len(skipped) > 0 {
		w.ix.lg.Warn("skipping records whose dataset or id carries a control byte",
			zap.String("spaceId", w.sp.Id()), zap.String("objectId", objectId),
			zap.String("dataset", dataset), zap.Int("count", len(skipped)),
			zap.String("first", strconv.Quote(skipped[0])))
	}
}

// streamChunks runs a per-record chunker. On the cold cursor (0) nothing
// is stored, so it applies entries blind. On an incremental advance it
// hash-checks each re-streamed record and skips re-embedding ones whose
// indexed text is unchanged — e.g. a memory item bumped only on
// accessCount, or a chat message that got a reaction.
func (w *spaceWorker) streamChunks(ctx context.Context, ch index.Chunker, objectId string, from objectRead, page *pageOps, links *objectLinks) error {
	var entries []index.IndexEntry
	if err := ch.ChunksSince(ctx, w.sp, objectId, from.since, func(e index.IndexEntry) error {
		entries = append(entries, e)
		return nil
	}); err != nil {
		return err
	}
	_, whole := ch.(index.WholeCollectionLinks)
	planLinks(entries, objectId, ch.Dataset(), whole, links)
	if !from.stored {
		w.plan(entries, nil, objectId, ch.Dataset(), page)
		return nil
	}
	bases := make([]string, 0, len(entries))
	for _, e := range entries {
		// Same id guard planDocs applies: a record id carrying the chunk
		// separator produces a base byte-identical to a legitimate
		// record's chunk doc, which would pull that doc into `stored` and
		// get it deleted as vanished (planDocs never re-lists it).
		if e.Data != "" && indexableId(e.RecordId) && indexableId(e.Dataset) {
			bases = append(bases, docId(e.ObjectId, e.Dataset, e.RecordId))
		}
	}
	// Per-record chunk sets, so a re-streamed record with unchanged text
	// keeps its vectors and one that shrank drops its trailing chunks.
	stored, err := w.ix.store.DocHashesByRecords(ctx, w.sp.Id(), bases)
	if err != nil {
		return err
	}
	w.plan(entries, stored, objectId, ch.Dataset(), page)
	return nil
}

// objectRow returns the object's shared-objects row, tombstones
// included, or nil when the object has no row (some objects only ever
// see dataset writes).
func (w *spaceWorker) objectRow(ctx context.Context, objectId string) (*anyenc.Value, error) {
	row, err := w.sp.QueryObjects().
		Projection(space.ProjectionOpts{IncludeDeleted: true}).
		Filter(query.Key{Path: idPath, Filter: query.NewComp(query.CompOpEq, objectId)}).
		One(ctx)
	if errors.Is(err, space.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return row, nil
}

// typeSet extracts the row's membership (its type, its collections,
// itself when it is a definition) into a set. Empty for nil rows.
func typeSet(row *anyenc.Value) map[string]bool { return index.Members(row) }

// drainPending wraps drainRounds with embed-process reporting through
// the shared procReporter: elapsed-work gate (a usual one-message
// drain finishes in well under a second and never appears), progress
// per landed batch, mid-batch gate ticks + heartbeat, one terminal.
// Total = docs embedded so far + the pending count, re-read at every
// round start, so late-arriving docs extend the bar instead of
// overflowing it; the round-start counters land before begin, so the
// started frame already carries them.
// drainPending is the embed loop's drain: it waits out the start delay.
func (w *spaceWorker) drainPending(ctx context.Context) error {
	return w.drain(ctx, true)
}

// drain is one drain with its process row. delay: wait out the start
// delay before the first batch.
func (w *spaceWorker) drain(ctx context.Context, delay bool) error {
	rep := newProcReporter(w.ix.opts.OnProcess,
		ProcessUpdate{Kind: ProcessKindEmbed, SpaceId: w.sp.Id()}, w.ix.opts.AnnounceAfter)
	var embedded int64
	total := int64(-1)
	err := w.drainRounds(ctx, delay, func(landed, remaining int) {
		if landed > 0 {
			embedded += int64(landed)
			rep.progress(embedded, -1, "")
			return
		}
		// A round that found work: a frame only when the total moved.
		if t := embedded + int64(remaining); remaining >= 0 && t != total {
			total = t
			rep.progress(embedded, t, "")
		}
		rep.begin()
	}, rep.embedding)
	rep.finish(ctx, err)
	return err
}

// drainRounds embeds and lands pending docs until the queue is empty,
// past the texts the embedder defers (docs/13-index.md § Embed loop).
// progress gets (0, pending or -1) per round, (landed, -1) per batch.
func (w *spaceWorker) drainRounds(ctx context.Context, delay bool, progress func(landed, remaining int), status func(EmbedStatus)) error {
	spaceId := w.sp.Id()
	batch := w.ix.opts.EmbedBatch
	conc := w.ix.opts.EmbedConcurrency
	emb := w.ix.opts.Embedder
	// report tells the process row what the drain does, on change.
	var last *EmbedStatus
	report := func(st EmbedStatus) {
		if status == nil || (last != nil && last.Phase == st.Phase && last.Reason == st.Reason && slices.Equal(last.Backends, st.Backends)) {
			return
		}
		last = &st
		status(st)
	}
	// An embedder that readies a faster runtime in the background gets
	// to finish that before every round that has work (BulkPreparer).
	preparer, _ := emb.(BulkPreparer)
	prepared, how := false, "" // the last prepare had to wait; how it went
	prepare := func() error {
		prepared, how = false, ""
		if preparer != nil {
			how = preparer.PrepareBulk(ctx, func() {
				prepared = true
				report(EmbedStatus{Phase: EmbedPhasePreparing})
			})
		}
		return ctx.Err()
	}
	// left counts the docs this pass leaves for later; after is the last
	// doc it read, which it then pages on from: no write moves an id.
	// wake is the embedder's word that the docs left may embed now.
	left, after := 0, ""
	var wake <-chan struct{}
	deferrer, _ := emb.(BulkDeferrer)
	// endedAt is when the pass first reached the end of the queue: the docs
	// it left are sent again on the embedder's word, or a period after that.
	// quiet: the row is not embedding until a vector comes, after a wait or
	// docs left behind.
	var endedAt time.Time
	quiet := false
	// peeked: the last page was of newly pending docs. ended: the cursor
	// reached the end, and only named docs are read until the next pass.
	peeked, ended := false, false
	// deferred are the inputs this pass left without a vector, by doc:
	// none is sent again in it while its text and title stand, whichever
	// read finds it. stuck counts the pages in a row, with nothing left
	// behind, of which a doc took no vector.
	deferred := deferredInputs{seed: maphash.MakeSeed(), by: map[string]uint64{}}
	stuck := 0
	var passErr error // a vector the embedder neither gave nor deferred
	startPass := func() {
		// Over docs left behind: nothing is embedding until one of them does.
		if quiet = left > 0; quiet {
			report(EmbedStatus{Phase: EmbedPhasePreparing})
		}
		left, after, peeked, ended, passErr = 0, "", false, false, nil
		clear(deferred.by)
		if deferrer != nil {
			wake = deferrer.DeferredWake()
		}
	}
	startPass()
	// endPass runs when a pass reached the end of the queue. done: the
	// queue is drained. Otherwise the next pass is due and has begun, or
	// named docs wait, or it has waited for either or the embedder's word.
	endPass := func() (done bool, err error) {
		if passErr != nil {
			return false, passErr
		}
		if left == 0 {
			return true, nil
		}
		if !ended {
			ended, endedAt = true, time.Now()
		}
		// The period first: named docs that keep coming do not put it off.
		if time.Since(endedAt) >= w.ix.opts.PendingEvery {
			startPass()
			return false, nil
		}
		if w.fresh.any() { // named since the last look: no wait
			return false, nil
		}
		quiet = true
		report(EmbedStatus{Phase: EmbedPhasePreparing})
		timer := time.NewTimer(time.Until(endedAt.Add(w.ix.opts.PendingEvery)))
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-w.embedCh: // new texts: read by name, the cursor stays
		case <-wake:
			startPass()
		case <-timer.C:
			startPass()
		}
		return false, nil
	}
	first := true
	for {
		if first {
			// The waits can be long: the backlog is announced before them
			// and read after them.
			n, err := w.ix.store.PendingCount(ctx, spaceId)
			if err != nil {
				return err
			}
			if n == 0 {
				return nil
			}
			var wait time.Duration
			if delay {
				wait = time.Until(w.ix.embedFrom)
			}
			if wait > 0 {
				report(EmbedStatus{Phase: EmbedPhaseWaiting})
			} else {
				report(EmbedStatus{Phase: EmbedPhaseEmbedding})
			}
			progress(0, n) // the started frame carries the phase
			// The drain sends nothing under its waits: the embedder keeps
			// what it loaded for it until the drain returns.
			if h, ok := emb.(BulkHolder); ok {
				defer h.HoldBulk()()
			}
			if wait > 0 {
				// The embedder readies its runtime under the delay; the
				// prepare below then waits only for what is left.
				if preparer != nil {
					early, stop := context.WithCancel(ctx)
					done := make(chan struct{})
					go func() {
						defer close(done)
						preparer.PrepareBulk(early, nil)
					}()
					defer func() {
						stop()
						<-done
					}()
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(wait):
				}
			}
			asked := time.Now()
			if err := prepare(); err != nil {
				return err
			}
			if wait > 0 || preparer != nil {
				w.ix.logBulkOpened(wait > 0, prepared, how, time.Since(asked))
			}
			startPass() // what the embedder said while it prepared is old
		}
		// With texts left behind, the embedder's word starts the pass over,
		// and so does a period from its end. Named docs get a page of their
		// own between two from the cursor (docs/13-index.md § Embed loop).
		var ids, texts []string
		peek, short := false, false
		if left > 0 {
			select {
			case <-wake:
				startPass()
			default:
			}
		}
		// Past its end a pass reads named docs alone, which do not put the
		// period off.
		if left > 0 && ended && time.Since(endedAt) >= w.ix.opts.PendingEvery {
			startPass()
		}
		// Taken only on the turn that embeds them: they keep their order.
		if left > 0 && (!peeked || ended) {
			if fresh := w.fresh.take(batch * conc); len(fresh) > 0 {
				var err error
				if ids, texts, err = w.ix.store.PendingByIds(ctx, spaceId, fresh); err != nil {
					return err
				}
				peek = len(ids) > 0
			}
		}
		peeked = peek
		if !peek && ended {
			// The cursor has nothing more to read in this pass.
			if done, err := endPass(); done || err != nil {
				return err
			}
			continue
		}
		if !peek {
			// With nothing left behind every page is the head of the queue,
			// and a doc that went pending before this read is in it or
			// behind it. A head that took no vector twice is read past.
			from := after
			if left == 0 && stuck < 2 {
				from = ""
				w.fresh.reset()
			}
			var err error
			if ids, texts, err = w.ix.store.PendingAfter(ctx, spaceId, from, batch*conc); err != nil {
				return err
			}
			if len(ids) == 0 {
				if done, err := endPass(); done || err != nil {
					return err
				}
				continue
			}
			after, short = ids[len(ids)-1], len(ids) < batch*conc
		}
		if !first {
			if err := prepare(); err != nil {
				return err
			}
		}
		first = false
		// After the wait: the names the texts embed under are current.
		titles, err := w.ix.store.DocTitles(ctx, spaceId, ids)
		if err != nil {
			return err
		}
		if ids, texts, titles = deferred.without(ids, texts, titles); len(ids) == 0 {
			if !peek && short {
				if done, err := endPass(); done || err != nil {
					return err
				}
			}
			continue
		}
		// After a wait; a round that follows a batch keeps its runtimes. A
		// pass over texts left behind is embedding once one of them embeds.
		if !quiet && !peek && (last == nil || last.Phase != EmbedPhaseEmbedding) {
			report(EmbedStatus{Phase: EmbedPhaseEmbedding})
		}
		// Counted after the waits: what arrived meanwhile is in the total.
		remaining, cerr := w.ix.store.PendingCount(ctx, spaceId)
		if cerr != nil {
			remaining = -1 // progress keeps the last known total
		}
		progress(0, remaining)

		// Split the page into batch-sized chunks, embed concurrently.
		type chunk struct {
			ids    []string
			texts  []string
			titles []string // nil unless documents embed under their names
			vecs   [][]float32
			route  EmbedRoute
			err    error
			// missing: vectors the embedder neither gave nor deferred.
			missing error
		}
		var chunks []*chunk
		for off := 0; off < len(ids); off += batch {
			end := min(off+batch, len(ids))
			c := &chunk{ids: ids[off:end], texts: texts[off:end]}
			if titles != nil {
				c.titles = titles[off:end]
			}
			chunks = append(chunks, c)
		}
		var wg sync.WaitGroup
		sem := make(chan struct{}, conc)
		for _, c := range chunks {
			wg.Add(1)
			sem <- struct{}{}
			go func(c *chunk) {
				defer wg.Done()
				defer func() { <-sem }()
				if re, ok := emb.(RoutedEmbedder); ok {
					c.vecs, c.route, c.err = re.EmbedDocsRouted(ctx, c.titles, c.texts)
				} else {
					if te, ok := emb.(TitleEmbedder); ok && c.titles != nil {
						c.vecs, c.err = te.EmbedTitledDocs(ctx, c.titles, c.texts)
					} else {
						c.vecs, c.err = emb.EmbedDocs(ctx, c.texts)
					}
					c.route.Backends = embedBackends(emb)
				}
				// Only texts a route declares deferred may lack a vector. Others
				// stay pending too and end the pass in an error; the rest lands.
				if missing, err := declaredVectors(c.vecs, c.route.Deferred); err != nil {
					c.route.Deferred, c.missing = missing, err
				}
			}(c)
		}
		wg.Wait()

		// What the embedder left without a vector stays pending.
		for _, c := range chunks {
			deferred.note(c.ids, c.texts, c.titles, c.vecs)
			c.ids, c.texts, c.titles, c.vecs = embeddedDocs(c.ids, c.texts, c.titles, c.vecs)
			left += c.route.Deferred
			if c.missing != nil && passErr == nil {
				passErr = c.missing
			}
		}
		// First embedded vector teaches the store its dimension (no
		// boot-time probe — an embedder down at boot just starts here).
		for _, c := range chunks {
			if len(c.vecs) > 0 && len(c.vecs[0]) > 0 {
				if err := w.ix.store.EnsureDim(ctx, len(c.vecs[0])); err != nil {
					return err
				}
				break
			}
		}
		// Land what embedded — a failed chunk may still carry a leading
		// prefix (Embedder.EmbedDocs); the rest of its docs stay pending
		// (the ticker retries) and we surface the error after.
		var firstErr error
		took, skipped := 0, false
		for _, c := range chunks {
			if n := len(c.vecs); n > 0 {
				// What the embedder computed, whether or not it lands.
				quiet = false
				report(EmbedStatus{Phase: EmbedPhaseEmbedding, Backends: c.route.Backends, Reason: c.route.Reason})
				var titles []string
				if c.titles != nil {
					titles = c.titles[:n]
				}
				// A doc rewritten, renamed or deleted while it embedded
				// takes no vector and is not counted.
				got, err := w.ix.store.SetTitledVectors(ctx, spaceId, c.ids[:n], c.texts[:n], titles, c.vecs)
				if err != nil {
					return err
				}
				if got > 0 {
					took += got
					progress(got, -1)
				}
				// One that changed under its embedding stays pending behind
				// the cursor: it is read again with the newly pending docs,
				// or with the head when nothing was left behind.
				if got < n && left > 0 {
					w.fresh.add(c.ids[:n])
				}
				skipped = skipped || got < n
			} else if c.err == nil && c.missing == nil && c.route.Deferred > 0 && last != nil && last.Phase == EmbedPhaseEmbedding {
				// A batch left pending whole: no runtime embedded it.
				report(EmbedStatus{Phase: EmbedPhaseEmbedding})
			}
			if c.err != nil && firstErr == nil {
				firstErr = c.err
			}
		}
		if took > 0 {
			if _, err := w.ix.store.EnsureVectorIndex(ctx, spaceId); err != nil {
				return err
			}
		}
		if firstErr != nil {
			// Embedder down for some chunk: pipeline freezes (those docs
			// stay pending), FTS unaffected; the ticker retries.
			return firstErr
		}
		if !peek {
			if left == 0 && skipped {
				stuck++
			} else {
				stuck = 0
			}
		}
		if !peek && short { // last page
			// Its end is not the queue's when a doc of it took no vector:
			// the head is read once more.
			if stuck == 1 {
				continue
			}
			if done, err := endPass(); done || err != nil {
				return err
			}
		}
	}
}

// deferredInputsMax bounds what a pass remembers of the docs it left
// deferred; past it a doc can be sent twice in one pass.
const deferredInputsMax = 1 << 16

// deferredInputs are the docs a pass left without a vector, each with a
// hash of the title and text it was sent with.
type deferredInputs struct {
	seed maphash.Seed
	by   map[string]uint64
}

func (d *deferredInputs) hash(title, text string) uint64 {
	var h maphash.Hash
	h.SetSeed(d.seed)
	_, _ = h.WriteString(title)
	_ = h.WriteByte(0)
	_, _ = h.WriteString(text)
	return h.Sum64()
}

// note takes a batch as it came back: a doc without a vector is
// remembered with its input, one with a vector forgotten. titles may be
// nil, vecs a prefix of the batch.
func (d *deferredInputs) note(ids, texts, titles []string, vecs [][]float32) {
	for i, v := range vecs {
		title := ""
		if titles != nil {
			title = titles[i]
		}
		switch {
		case len(v) > 0:
			delete(d.by, ids[i])
		case len(d.by) < deferredInputsMax:
			d.by[ids[i]] = d.hash(title, texts[i])
		}
	}
}

// without drops from a page the docs whose input is the one remembered.
func (d *deferredInputs) without(ids, texts, titles []string) ([]string, []string, []string) {
	if len(d.by) == 0 {
		return ids, texts, titles
	}
	keptIds, keptTexts, keptTitles := ids[:0:0], texts[:0:0], titles[:0:0]
	for i, id := range ids {
		title := ""
		if titles != nil {
			title = titles[i]
		}
		if sum, ok := d.by[id]; ok && sum == d.hash(title, texts[i]) {
			continue
		}
		keptIds, keptTexts = append(keptIds, id), append(keptTexts, texts[i])
		if titles != nil {
			keptTitles = append(keptTitles, title)
		}
	}
	return keptIds, keptTexts, keptTitles
}

// logBulkOpened says, once per run, when bulk embedding got past its
// waits, whether the start delay or the embedder was the later one, and
// how the embedder's preparation went (Bulk*; "" = it has none).
func (ix *Indexer) logBulkOpened(delayed, prepared bool, how string, preparedFor time.Duration) {
	ix.bulkOpened.Do(func() {
		fields := bulkOpenedFields(delayed, prepared, how, preparedFor)
		fields = append(fields, zap.Duration("startDelay", ix.opts.EmbedStartDelay))
		if !ix.embedFrom.IsZero() {
			fields = append(fields, zap.Duration("sinceStart",
				time.Since(ix.embedFrom.Add(-ix.opts.EmbedStartDelay)).Round(time.Millisecond)))
		}
		// Not ix.lg: an Indexer built without New has none.
		logger.NewNamed("indexer").Info("bulk embedding opened", fields...)
	})
}

func bulkOpenedFields(delayed, prepared bool, how string, preparedFor time.Duration) []zap.Field {
	by := "no_wait"
	switch {
	case prepared:
		by = "embedder"
	case delayed:
		by = "start_delay"
	}
	fields := []zap.Field{zap.String("openedBy", by)}
	if how != "" {
		fields = append(fields, zap.String("embedder", how))
	}
	if prepared {
		fields = append(fields, zap.Duration("embedderWaitPastDelay", preparedFor.Round(time.Millisecond)))
	}
	return fields
}

// declaredVectors checks that a batch lacks a vector for exactly the
// deferred texts its route declares, and counts the ones it lacks.
func declaredVectors(vecs [][]float32, deferred int) (missing int, err error) {
	for _, v := range vecs {
		if len(v) == 0 {
			missing++
		}
	}
	if missing != deferred {
		err = fmt.Errorf("indexer: the embedder declared %d of %d texts deferred and returned no vector for %d", deferred, len(vecs), missing)
	}
	return missing, err
}

// embeddedDocs drops the docs of a batch whose vector is nil: the texts
// the embedder deferred. vecs may be a prefix of the batch (a failed
// one); the result's vectors pair with the head of its ids.
func embeddedDocs(ids, texts, titles []string, vecs [][]float32) ([]string, []string, []string, [][]float32) {
	if !slices.ContainsFunc(vecs, func(v []float32) bool { return len(v) == 0 }) {
		return ids, texts, titles, vecs
	}
	var (
		outIds, outTexts, outTitles []string
		outVecs                     [][]float32
	)
	for i, v := range vecs {
		if len(v) == 0 {
			continue
		}
		outIds = append(outIds, ids[i])
		outTexts = append(outTexts, texts[i])
		if titles != nil {
			outTitles = append(outTitles, titles[i])
		}
		outVecs = append(outVecs, v)
	}
	if titles != nil && outTitles == nil {
		outTitles = []string{}
	}
	return outIds, outTexts, outTitles, outVecs
}

// openIndex opens the space's collection, ensuring its indexes and
// rewriting an old full-text layout in place. A failure is logged (a
// stopped worker is not one) and the first advance opens it again.
func (w *spaceWorker) openIndex(ctx context.Context) {
	if _, err := w.ix.store.spaceColl(ctx, w.sp.Id()); err != nil && ctx.Err() == nil {
		w.ix.lg.Warn("open the space's index", zap.String("spaceId", w.sp.Id()), zap.Error(err))
	}
}

// backfillPending queues the docs a run without an embedder left with
// neither a vector nor the pending mark. The cursor row's embed field
// lags the cursor exactly when such docs may exist (embed_backfill.go):
// the sweep marks them, nudges the embed loop and catches the field up.
// A failed sweep is logged and retried on the next start: the advance
// never catches the field up on its own.
func (w *spaceWorker) backfillPending(ctx context.Context) {
	if !w.ix.HasEmbedder() {
		return
	}
	spaceId := w.sp.Id()
	needed, seq, err := w.ix.store.EmbedBackfillNeeded(ctx, spaceId)
	if err != nil {
		w.ix.lg.Warn("read embed cursor", zap.String("spaceId", spaceId), zap.Error(err))
		return
	}
	if !needed {
		return
	}
	n, err := w.ix.store.BackfillPending(ctx, spaceId)
	if n > 0 {
		// Whatever got marked can drain, even after a failure below.
		w.nudgeEmbed(nil)
	}
	if err != nil {
		if ctx.Err() == nil {
			w.ix.lg.Warn("embed backfill failed; retried on next start", zap.String("spaceId", spaceId), zap.Error(err))
		}
		return
	}
	if err := w.ix.store.StampEmbed(ctx, spaceId, seq); err != nil {
		w.ix.lg.Warn("write embed cursor", zap.String("spaceId", spaceId), zap.Error(err))
		return
	}
	if n > 0 {
		w.ix.lg.Info("queued docs indexed without an embedder", zap.String("spaceId", spaceId), zap.Int("docs", n))
	}
}

// backfillLinks rebuilds the space's edges from its records when they
// predate the link sink's layout (a db indexed before links existed,
// or a layout bump): the collection is dropped, every object the feed
// knows is re-extracted once through the chunkers and only its edges
// are kept, landed page by page — text docs are not touched, so
// nothing re-embeds — and the layout is stamped at the end. A failure
// is logged and retried on the next start (the stamp stays behind).
// Reported on the process view past AnnounceAfter like an advance.
func (w *spaceWorker) backfillLinks(ctx context.Context) {
	spaceId := w.sp.Id()
	needed, err := w.ix.store.LinksBackfillNeeded(ctx, spaceId)
	if err != nil {
		w.ix.lg.Warn("read links version", zap.String("spaceId", spaceId), zap.Error(err))
		return
	}
	if !needed {
		// A never-indexed space (cursor 0) carries no stamp yet: its
		// first landed page writes it. Only an already-stamped row
		// spares the advance that write.
		v, verr := w.ix.store.LinksVersion(ctx, spaceId)
		w.linksStamped = verr == nil && v == linksSchemaVersion
		return
	}
	w.ix.lg.Info("backfilling links", zap.String("spaceId", spaceId))
	rep := newProcReporter(w.ix.opts.OnProcess,
		ProcessUpdate{Kind: ProcessKindLinksBackfill, SpaceId: spaceId}, w.ix.opts.AnnounceAfter)
	rep.begin()
	err = w.backfillLinksPages(ctx, rep)
	rep.finish(ctx, err)
	if err != nil {
		w.ix.lg.Warn("links backfill failed; retried on next start", zap.String("spaceId", spaceId), zap.Error(err))
		w.linksBackfillFailed = true
		return
	}
	w.linksStamped = true
}

func (w *spaceWorker) backfillLinksPages(ctx context.Context, rep *procReporter) error {
	spaceId := w.sp.Id()
	if err := w.ix.store.ResetLinks(ctx, spaceId); err != nil {
		return err
	}
	seen := map[string]bool{}
	var from uint64
	var objects int64
	for {
		changes, err := w.sp.Changes().ChangedSince(ctx, from, w.ix.opts.BatchLimit)
		if err != nil {
			return err
		}
		if len(changes) == 0 {
			break
		}
		var ops LinkOps
		for _, ch := range changes {
			if ch.Deleted || seen[ch.ObjectId] {
				continue
			}
			seen[ch.ObjectId] = true
			// Cursor 0: the diff sees nothing stored and emits every
			// edge as an upsert; the collection was just dropped, so
			// that is exact.
			var page pageOps
			if err := w.collectObject(ctx, ch.ObjectId, objectRead{}, &page); err != nil {
				// One unreadable object must not hold the whole space
				// back: its edges arrive with its next change.
				w.ix.lg.Warn("links backfill: object skipped", zap.String("spaceId", spaceId),
					zap.String("objectId", ch.ObjectId), zap.Error(err))
				continue
			}
			ops.Ups = append(ops.Ups, page.links.Ups...)
			ops.Seqs = append(ops.Seqs, page.links.Seqs...)
			objects++
		}
		if err := w.ix.store.ApplyLinks(ctx, spaceId, &ops); err != nil {
			return err
		}
		rep.progress(objects, -1, "")
		from = changes[len(changes)-1].ApplySeq
		if len(changes) < w.ix.opts.BatchLimit {
			break
		}
	}
	return w.ix.store.StampLinksVersion(ctx, spaceId)
}
