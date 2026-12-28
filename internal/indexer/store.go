package indexer

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	anystore "github.com/anyproto/any-store/v2"
	"github.com/anyproto/any-store/v2/anyenc"
	"github.com/anyproto/any-store/v2/query"
	"github.com/anyproto/any-sync-sdk"

	"github.com/anyproto/any/internal/editor"
	"github.com/anyproto/any/internal/index"
)

// cursorsCollection holds one row per space ({id: spaceId, seq, gen,
// links, embed}) plus
// the metaDocId row recording the vector configuration the DB was
// created with.
const (
	cursorsCollection = "cursors"
	metaDocId         = "_meta"
	// indexSchemaVersion is bumped on incompatible store-layout changes:
	// v2 = objectId:dataset:recordId primary keys; v3 = editor_blocks
	// indexed as coalesced windows (win_<anchor>) instead of one doc per
	// block; v4 = any-store alpha.15 FTS (postings format v2 — FTS v1
	// indexes have no on-disk back-compat, so the index must be rebuilt);
	// v5 = eviction keyed on ObjectChange.Deleted (rebuild drops docs of
	// deleted objects) + default-on property indexing under scope
	// "props" (rebuild backfills "name: value" entries for existing
	// rows) + type-definition rows excluded from the prop chunker and
	// short prop docs no longer embedded (rebuild purges stale
	// type-name docs and name vectors); v6 = long records split into
	// chunk docs (`base<U+001F>n` ids + `chunk` field — rebuild replaces
	// whole-record docs with chunked ones); v7 = property entries carry
	// the property name as Title, and the doc hash covers it (rebuild
	// backfills the name onto chunks past the first, which were indexed
	// as bare value text); v8 = the object's name in its own full-text
	// field (nameField) — a v7 db is adopted: its stamp moves at open and
	// each collection is rewritten in place on its first open
	// (upgradeFTS), so nothing re-embeds. Any other mismatch =
	// ErrIndexRebuildRequired, which the boot answers by removing and
	// rebuilding the db; the docs themselves are never migrated — the
	// index is derived state (re-indexes on the next change). The stamp
	// is read only in a db that passed indexDBFormat.
	indexSchemaVersion = 8

	// indexDBFormat is the oldest any-store on-disk format an index db is
	// read in: a db in an older one is rebuilt, never copied. Raised by
	// hand, not with the library: a rebuild re-embeds every space.
	indexDBFormat = 6
)

// A fresh index db has to satisfy indexDBFormat, or every boot rebuilds.
const _ = uint(anystore.LatestSchemaFormat - indexDBFormat)

// Store is the indexer-owned any-store database: one collection per
// space, each carrying a BM25 full-text index on `name` + `data` (+
// `title` under a title boost) and (when dim > 0) an IVF-SQ cosine
// vector index on `vector`.
//
// Doc shape: {id: objectId:dataset:recordId, scope, objectId, dataset,
// recordId, data | name, title, hash, applySeq, vector?, pending?}. The
// object's name doc carries its text in `name` (nameField), every other
// doc in `data`. `pending: 1` marks a doc whose text awaits embedding —
// the embed loop drains them; the field is removed once the vector
// lands.
type Store struct {
	db   anystore.DB
	path string
	// markPending: stamp text-bearing upserts as pending-embedding.
	// True whenever an embedder is configured — even while it's
	// unreachable or the dimension is still unknown, so an outage
	// freezes the vector pipeline without losing work.
	markPending bool
	// embedTitles: editor windows embed under their object's name, so
	// DocTitles answers and a rename re-marks their vectors pending.
	embedTitles bool

	// vectorMode selects the ANN index strategy (see vectorIndexParams);
	// "" resolves to the default. Set once at boot, before any search.
	vectorMode string
	// FTS BM25 tuning (any-store FulltextParams), set once at boot.
	// 0 = engine default. titleWeight is the BM25F boost for the `title`
	// field (editor heading / method sig / memory context) over `data`.
	ftsB, ftsK1, titleWeight float64

	// chunkRunes is the split target the docs in this DB were written
	// with (chunk.go). Pinned in `_meta`: it decides every doc id and
	// every doc's text, so changing it silently would leave existing
	// records on their old boundaries — same text ranking differently by
	// when it was last written, with stale trailing chunks under the old
	// scheme.
	chunkRunes int
	// embedder is the stamp of the embedder whose vectors this DB holds
	// ("" = unknown), persisted in the meta row.
	embedder string
	// fresh: this open created the db, so it holds no one's vectors.
	fresh bool

	mu     sync.Mutex
	dim    int // 0 = unknown yet; learned lazily via EnsureDim
	colls  map[string]anystore.Collection
	hasVec map[string]bool // spaceId → EnsureVectorIndex confirmed the index since open

	// ftsUpgrades counts the collections upgradeFTS rewrote; ftsRetryAt
	// holds, per space, when a failed rewrite may be tried again.
	ftsUpgrades atomic.Int32
	ftsRetryAt  map[string]time.Time
	// onFTSUpgrade, when set, is told when a rewrite starts (the lock
	// is held, the collection still lacks the field) and returns the
	// function to call when it ends — the indexer's process report.
	onFTSUpgrade func(ctx context.Context, spaceId string) func(error)
}

// SetFTSUpgradeHook installs the observer of in-place full-text
// rewrites (upgradeFTS). Set before the first collection opens.
func (s *Store) SetFTSUpgradeHook(fn func(ctx context.Context, spaceId string) func(error)) {
	s.onFTSUpgrade = fn
}

// SetVectorMode picks the ANN index strategy for indexes created after the
// call (existing indexes keep their mode until rebuilt). Empty = default.
func (s *Store) SetVectorMode(mode string) { s.vectorMode = mode }

// SetEmbedTitles tells the store whether documents embed under their
// object's name (TitleEmbedder). Call before indexing starts.
func (s *Store) SetEmbedTitles(on bool) { s.embedTitles = on }

// SetFTSParams sets the BM25 tuning for FTS indexes created after the
// call. All three are part of the index definition: b, k1 and the
// weights are compared by EnsureIndex, and whether titleWeight is zero
// decides the FIELD SET (`name` + `data`, or those plus `title`), so any
// change against an existing index fails its open with
// ErrIndexMismatch and takes a rebuild.
func (s *Store) SetFTSParams(b, k1, titleWeight float64) {
	s.ftsB, s.ftsK1, s.titleWeight = b, k1, titleWeight
}

// ftsParams builds the any-store FulltextParams from the configured BM25
// tuning, or nil to use engine defaults (b=0.75, k1=1.2, no field boost).
func (s *Store) ftsParams() *anystore.FulltextParams {
	if s.ftsB == 0 && s.ftsK1 == 0 && s.titleWeight == 0 {
		return nil
	}
	p := &anystore.FulltextParams{B: s.ftsB, K1: s.ftsK1}
	if s.titleWeight > 0 {
		p.Weights = map[string]float64{"title": s.titleWeight}
	}
	return p
}

// Hit is one search result row. Score semantics depend on the leg: BM25
// score (higher = better) for FTS, RRF score after fusion; the vector
// leg's raw cosine distance is folded before it reaches callers.
type Hit struct {
	Scope    string
	ObjectId string
	Dataset  string
	RecordId string
	Chunk    int // 0-based chunk of the record this doc holds (chunk.go)
	Data     string
	Score    float64
	// Match is the title pass's tier (api.SearchMatch*); empty for a
	// content hit.
	Match string
}

// DocUpsert pairs an entry with its (optional) embedding. A nil Vector
// while the store has a vector index stores the doc as pending.
type DocUpsert struct {
	Entry  index.IndexEntry
	Chunk  int // which chunk of the record Entry.Data holds (expandEntry)
	Vector []float32
}

// OpenStore opens (or creates) the index DB at path. dim is the
// configured vector dimension; 0 means "unknown — learn it from the
// first successful embedding" (EnsureDim). embedderConfigured turns on
// pending-marking even before the dimension is known. A dim change
// against an existing DB is a hard error — the index must be rebuilt, as
// for a damaged db (RefuseDamaged) and for one in an older on-disk format.
func OpenStore(ctx context.Context, path string, dim int, embedderConfigured bool) (_ *Store, err error) {
	defer func() { err = RefuseDamaged(err) }()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("indexer: create index dir: %w", err)
	}
	// The durability and page-pool settings the SDK gives sdk.db: the pool
	// (sized by the SDK, first caller wins) is shared by both stores, with
	// overflow falling back to the heap. Without the idle flush the WAL is
	// checkpointed only at the commit-path threshold and the whole backlog
	// is replayed on every open; the sentinel adds a quick check after an
	// unclean shutdown.
	anysyncsdk.InitPageBuffer()
	db, err := anystore.Open(ctx, path, &anystore.Config{
		UseGlobalPageBuffer: true,
		Durability: anystore.DurabilityConfig{
			AutoFlush: true,
			IdleAfter: 20 * time.Second,
			FlushMode: anystore.FlushModeCheckpointPassive,
			Sentinel:  true,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("indexer: open index db: %w", err)
	}
	format, err := anystore.SchemaFormat(db)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("indexer: open index db: %w", err)
	}
	if format < indexDBFormat {
		_ = db.Close()
		return nil, fmt.Errorf("%w: index db is in on-disk format %d, this build needs format %d", ErrIndexRebuildRequired, format, indexDBFormat)
	}
	s := newStore(db, path, dim, embedderConfigured)
	if err := s.checkMeta(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// damaged reports a damaged db file (anystore.ErrCorrupt): a rebuild
// loses nothing. A quick check that did not finish (a read error, a busy
// lock) is no damage, and neither is a cancelled or timed-out open: they
// delete nothing, and the next open checks again.
func damaged(err error) bool {
	return errors.Is(err, anystore.ErrCorrupt) &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

// RefuseDamaged returns err as a rebuild refusal when it is damage to the
// index db, and any other err unchanged. The cause stays %v so a boot
// chain never reads it as a corrupt sdk.db (server.StoreCorrupt).
func RefuseDamaged(err error) error {
	if err == nil || !damaged(err) {
		return err
	}
	return fmt.Errorf("%w: index db is damaged: %v", ErrIndexRebuildRequired, err)
}

// OpenStoreInMemory opens a throwaway in-memory store (tests).
func OpenStoreInMemory(ctx context.Context, dim int, embedderConfigured bool) (*Store, error) {
	db, err := anystore.Open(ctx, "", &anystore.Config{InMemory: true})
	if err != nil {
		return nil, err
	}
	s := newStore(db, "", dim, embedderConfigured)
	if err := s.checkMeta(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func newStore(db anystore.DB, path string, dim int, embedderConfigured bool) *Store {
	return &Store{
		db:   db,
		path: path,
		dim:  dim,
		// Without an embedder or a known dim nothing is ever marked
		// pending, so the embed loop and vector index stay dormant.
		markPending: embedderConfigured || dim > 0,
		colls:       map[string]anystore.Collection{},
		hasVec:      map[string]bool{},
		ftsRetryAt:  map[string]time.Time{},
	}
}

// Dim returns the current vector dimension (0 = not yet known).
func (s *Store) Dim() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dim
}

// checkMeta reconciles the configured dimension with the one the DB was
// built with: adopt the persisted dim when none is configured, persist
// the configured one when the DB has none, error on a real mismatch
// (EnsureIndex would also catch it, but per-collection and later — this
// surfaces it once, at open, with a clear remedy).
//
// Both mismatch arms wrap ErrIndexRebuildRequired as a PREFIX: the
// sentinel text leads, the cause follows.
func (s *Store) checkMeta(ctx context.Context) error {
	coll, err := s.db.Collection(ctx, cursorsCollection)
	if err != nil {
		return err
	}
	doc, err := coll.FindId(ctx, metaDocId)
	if errors.Is(err, anystore.ErrDocNotFound) {
		s.fresh = true
		return s.writeMeta(ctx, s.dim)
	}
	if err != nil {
		return err
	}
	v := doc.Value()
	schema := v.GetInt("schema")
	switch schema {
	case indexSchemaVersion:
	case indexSchemaVersion - 1:
		// v7 lacks the name field in every collection; each is moved onto
		// it in place on its first open (upgradeFTS), so the db only moves
		// its stamp — which an older build then cannot read, instead of
		// failing every space on an index definition it cannot apply. The
		// stored chunk target rides the restamp.
		if s.chunkRunes == 0 {
			s.chunkRunes = v.GetInt("chunkRunes")
		}
	default:
		return fmt.Errorf("%w: index db schema v%d, this build needs v%d", ErrIndexRebuildRequired, schema, indexSchemaVersion)
	}
	s.embedder = string(v.GetStringBytes("embedder"))
	dim := v.GetInt("dim")
	switch {
	case dim == s.dim:
	case s.dim == 0:
		s.dim = dim // adopt the dimension this DB was built with
	case dim == 0:
		// first run with a known dim: recorded below
	default:
		return fmt.Errorf("%w: index db was built with vector dim %d, configured %d", ErrIndexRebuildRequired, dim, s.dim)
	}
	if schema != indexSchemaVersion || dim != s.dim {
		return s.writeMeta(ctx, s.dim)
	}
	return nil
}

// PinChunkRunes records the chunk target this index's docs are written
// on, and refuses a db written on a different one — it decides every doc
// id and every doc's text, so mixing boundaries leaves the same text
// ranking differently by when it was last written, with stale trailing
// chunks under the old scheme.
//
// Separate from OpenStore because the authority is the indexer's
// resolved Options.ChunkRunes, which the caller only has after the store
// exists: taking it here means the pin can never describe a boundary the
// chunker isn't using (OpenIndexer passes Indexer.ChunkRunes()). A db
// written before the pin existed carries none and is adopted — and
// pinned on the spot, since nothing else writes that row.
func (s *Store) PinChunkRunes(ctx context.Context, n int) error {
	if n <= 0 {
		n = DefaultChunkRunes
	}
	s.chunkRunes = n
	coll, err := s.db.Collection(ctx, cursorsCollection)
	if err != nil {
		return err
	}
	doc, err := coll.FindId(ctx, metaDocId)
	if err != nil && !errors.Is(err, anystore.ErrDocNotFound) {
		return err
	}
	if err == nil {
		if got := doc.Value().GetInt("chunkRunes"); got != 0 && got != n {
			return fmt.Errorf("%w: index db was built with chunk target %d runes, this build uses %d", ErrIndexRebuildRequired, got, n)
		}
	}
	return s.writeMeta(ctx, s.dim)
}

// PinEmbedder records the embedder whose vectors this index holds and
// refuses a db another one built: two models' vectors in one index rank
// against each other meaninglessly, and the same dimension hides it. A
// db written before the stamp existed is adopted when legacy says its
// vectors may be this embedder's, or when it holds none: this open
// created it, or it never learned a dimension. A db stamped by one of
// twins holds this embedder's vector space and keeps its stamp.
func (s *Store) PinEmbedder(ctx context.Context, id string, legacy bool, twins ...string) error {
	coll, err := s.db.Collection(ctx, cursorsCollection)
	if err != nil {
		return err
	}
	doc, err := coll.FindId(ctx, metaDocId)
	if err != nil {
		return err
	}
	stored := string(doc.Value().GetStringBytes("embedder"))
	switch {
	case stored == id, stored != "" && slices.Contains(twins, stored):
		return nil
	case stored == "" && (legacy || s.fresh || doc.Value().GetInt("dim") == 0):
	default:
		return fmt.Errorf("%w: index db holds vectors of embedder %q, configured %q", ErrIndexRebuildRequired, stored, id)
	}
	s.embedder = id
	return s.writeMeta(ctx, s.Dim())
}

// writeMeta records what this db is built on: schema version, vector
// dimension, and the chunk target once PinChunkRunes has supplied it (0
// until then — an unpinned db is adopted, never refused).
func (s *Store) writeMeta(ctx context.Context, dim int) error {
	coll, err := s.db.Collection(ctx, cursorsCollection)
	if err != nil {
		return err
	}
	arena := &anyenc.Arena{}
	meta := arena.NewObject()
	meta.Set("id", arena.NewString(metaDocId))
	meta.Set("schema", arena.NewNumberInt(indexSchemaVersion))
	meta.Set("dim", arena.NewNumberInt(dim))
	meta.Set("chunkRunes", arena.NewNumberInt(s.chunkRunes))
	if s.embedder != "" {
		meta.Set("embedder", arena.NewString(s.embedder))
	}
	return coll.UpsertOne(ctx, meta)
}

// EnsureDim records the dimension learned from the first successful
// embedding. A no-op when it matches the known dim; an
// ErrIndexRebuildRequired when the embedder's output contradicts what
// this DB was built with (model changed under a populated index) — the
// vectors already stored are unusable. The boot never sees this one:
// the round fails and its docs stay pending until the index is removed
// or index.vector.dim names the new dimension, which the next boot
// answers with a rebuild.
//
// The meta write takes the store's write lock, which a rewrite in
// flight holds for seconds, so s.mu — the cache lock every read takes —
// is released around it.
func (s *Store) EnsureDim(ctx context.Context, dim int) error {
	if dim <= 0 {
		return fmt.Errorf("indexer: EnsureDim: invalid dim %d", dim)
	}
	s.mu.Lock()
	known := s.dim
	s.mu.Unlock()
	switch {
	case known == dim:
		return nil
	case known != 0:
		return fmt.Errorf("%w: embedder returned dim %d but the index db was built with %d — fix the model or remove %s to rebuild", ErrIndexRebuildRequired, dim, known, filepath.Dir(s.path))
	}
	if err := s.writeMeta(ctx, dim); err != nil {
		return err
	}
	s.mu.Lock()
	if s.dim == 0 {
		s.dim = dim
	}
	s.mu.Unlock()
	return nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

// spaceColl opens (or creates) the per-space collection and ensures its
// indexes — the WRITE side: every path that lands docs or vectors goes
// through it, and it is what a space's worker calls first, so the
// in-place rewrite of an old layout (upgradeFTS) runs on the worker's
// goroutine. Cached — EnsureIndex is idempotent but not free, and it
// takes the store's write lock. Reads use spaceCollRead.
func (s *Store) spaceColl(ctx context.Context, spaceId string) (anystore.Collection, error) {
	s.mu.Lock()
	if coll, ok := s.colls[spaceId]; ok {
		s.mu.Unlock()
		return coll, nil
	}
	s.mu.Unlock()

	coll, err := s.db.Collection(ctx, spaceId)
	if err != nil {
		return nil, err
	}
	// The vector index is NOT ensured here: IVF trains its quantizers
	// from existing documents, so it can only be created on a populated
	// collection — see EnsureVectorIndex, called from the embed path.
	// Structural deletes never need an objectId index (they are
	// primary-key prefix ranges on the objectId:dataset:recordId id
	// shape); the one below serves the search filter: with it the
	// planner can probe a small `objectId $in` residual per candidate
	// instead of walking the posting lists (host_filter.go).
	//
	// BM25 over `name` (the object's name, nameField) and `data`
	// (everything else). When titleWeight > 0, BM25F also covers the
	// boosted `title` field (heading / method sig / memory context);
	// otherwise the field set stays at the two so default ranking is
	// unchanged. b/k1 (if set) apply either way.
	indexes := s.indexInfos()
	upgraded, err := s.upgradeFTS(ctx, spaceId, coll, indexes)
	if err != nil {
		return nil, fmt.Errorf("indexer: upgrade fts index for %s: %w", spaceId, err)
	}
	// A rewrite ensures every index inside its own transaction, so the
	// collection is usable the moment it commits — no second wait on
	// the write lock behind other spaces' rewrites.
	if !upgraded {
		if err := coll.EnsureIndex(ctx, indexes...); err != nil {
			return nil, fmt.Errorf("indexer: ensure indexes for %s: %w", spaceId, err)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	// DropSpace follows the cancel of the space's worker: a handle that
	// reaches here on an ended ctx may be dropped already.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.colls[spaceId] = coll
	return coll, nil
}

// indexInfos is the index set of a space collection: objectId, the
// full-text index and, when docs are marked pending, the sparse pending
// index that backs the embed loop.
func (s *Store) indexInfos() []anystore.IndexInfo {
	indexes := []anystore.IndexInfo{
		{Name: objectIdIndex, Fields: []string{"objectId"}},
		s.ftsIndexInfo(),
	}
	if s.markPending {
		indexes = append(indexes, anystore.IndexInfo{Fields: []string{"pending"}, Sparse: true})
	}
	return indexes
}

// spaceCollRead is the READ side of spaceColl: the cached handle, or
// the collection as it is on disk with no DDL — and so with no wait on
// the store's write lock, which a rewrite in flight on this or another
// space holds for seconds (search-as-you-type must not park a request
// per keystroke behind it). A collection whose full-text index is
// missing or predates the layout answers ErrIndexNotReady until its
// worker's rewrite commits; a space never indexed has no collection and
// answers errNoIndex, which the legs read as empty.
func (s *Store) spaceCollRead(ctx context.Context, spaceId string) (anystore.Collection, error) {
	s.mu.Lock()
	if coll, ok := s.colls[spaceId]; ok {
		s.mu.Unlock()
		return coll, nil
	}
	s.mu.Unlock()
	coll, err := s.db.OpenCollection(ctx, spaceId)
	if errors.Is(err, anystore.ErrCollectionNotFound) {
		return nil, errNoIndex
	}
	if err != nil {
		return nil, err
	}
	if exists, hasName := ftsState(coll); !exists || !hasName {
		return nil, ErrIndexNotReady
	}
	return coll, nil
}

// nameField is the FTS field that holds an object's name — the text of
// the prop chunker's name entry (index.NamePropRecordId), stored here
// instead of in `data`. It is the index's FIRST field, so `^` anchors at
// the name's first token, and `$fields: ["name"]` scopes a clause to
// names only, which is what lets the title pass (titles.go) match "the
// title starts with" and "the title contains". The scope selects the
// documents that score, not the postings that are read: the engine
// keys postings by term, so a scoped clause still walks every posting
// of its terms, body included. An unscoped query matches every field,
// so content search sees names too. Only chunk 0 of a name carries the
// field: a later chunk (a name past the chunk bound) is a `data` doc,
// so `^` never anchors on the middle of a name.
const nameField = "name"

// ftsIndex is the name of the collection's full-text index.
const ftsIndex = "fts"

// nameDocSuffix ends the id of an object's name doc.
const nameDocSuffix = ":" + index.DatasetProp + ":" + index.NamePropRecordId

// titledDoc reports whether id is embedded under its object's name, and
// the object. Only editor windows are, so a rename re-embeds the
// object's text and never a chat's messages or a dataset's records.
func titledDoc(id string) (objectId string, ok bool) {
	objectId, rest, _ := strings.Cut(id, ":")
	_, recordId, _ := strings.Cut(rest, ":")
	return objectId, strings.HasPrefix(recordId, editor.WindowRecordPrefix)
}

// isNameDoc reports whether the entry is the object's name — the record
// whose first chunk holds its text in nameField.
func isNameDoc(e index.IndexEntry) bool {
	return e.Dataset == index.DatasetProp && e.RecordId == index.NamePropRecordId
}

// ftsIndexInfo is the full-text index this store creates: nameField
// first, then data, then title when a title boost is configured.
func (s *Store) ftsIndexInfo() anystore.IndexInfo {
	fields := []string{nameField, "data"}
	if s.titleWeight > 0 {
		fields = append(fields, "title")
	}
	return anystore.IndexInfo{Name: ftsIndex, Kind: anystore.IndexKindFulltext, Fields: fields, Fulltext: s.ftsParams()}
}

// nameDocFilter selects a collection's name docs (one scan — the pair
// has no index, and the upgrade runs once per space).
var nameDocFilter = query.And{
	query.Key{Path: []string{"dataset"}, Filter: query.NewComp(query.CompOpEq, index.DatasetProp)},
	query.Key{Path: []string{"recordId"}, Filter: query.NewComp(query.CompOpEq, index.NamePropRecordId)},
}

// ftsState reports whether the collection has its full-text index and
// whether that index carries nameField — the layout written before the
// field has it not.
func ftsState(coll anystore.Collection) (exists, hasName bool) {
	for _, ix := range coll.GetIndexes() {
		if info := ix.Info(); info.Name == ftsIndex {
			return true, slices.Contains(info.Fields, nameField)
		}
	}
	return false, false
}

// ftsLacksName reports whether the collection's full-text index exists
// without nameField — what upgradeFTS rewrites.
func ftsLacksName(coll anystore.Collection) bool {
	exists, hasName := ftsState(coll)
	return exists && !hasName
}

// ftsUpgradeBackoff is how long a failed rewrite is left alone: the
// next open of the space answers the failure at once instead of
// redoing the whole rewrite under the write lock for every caller.
const ftsUpgradeBackoff = time.Minute

// upgradeFTS moves a collection written before nameField onto the
// current full-text layout, in place: the index is dropped, the name
// docs' text moves from `data` to `name` (chunk 0 only, as ApplyPage
// writes it), and every index of the collection is ensured — the
// full-text one over the current field set, backfilled by any-store
// from the stored docs. Vectors, hashes, cursors and links are
// untouched, so nothing re-embeds. One write transaction, so a crash
// leaves either layout whole; the state is the index's own field list,
// so a collection still on the old layout is upgraded on its next open
// and one on the new layout costs a metadata read. The field list is
// read again once the transaction holds the write lock: a space's
// worker, its embed loop and the writers all open the collection at
// once on the first boot, and the one that enters second must find the
// first's work, not redo it. A caller whose ctx ended while it queued
// for the lock — a worker at shutdown — skips the rewrite, so teardown
// waits for at most the one in flight; the steps inside check ctx too,
// though any-store's own work does not. A collection without the index
// (new) is left to EnsureIndex. Two passes over the collection (the
// name docs, then the backfill): tens of seconds per 100k docs, once
// per space, reported through onFTSUpgrade while it runs. Returns
// whether it rewrote.
func (s *Store) upgradeFTS(ctx context.Context, spaceId string, coll anystore.Collection, indexes []anystore.IndexInfo) (bool, error) {
	if !ftsLacksName(coll) {
		return false, nil
	}
	s.mu.Lock()
	retryAt, failed := s.ftsRetryAt[spaceId]
	s.mu.Unlock()
	if failed && time.Now().Before(retryAt) {
		return false, fmt.Errorf("%w: the rewrite failed, next try after %s", ErrIndexNotReady, time.Until(retryAt).Round(time.Second))
	}
	tx, err := coll.WriteTx(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck — no-op after Commit
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !ftsLacksName(coll) {
		return false, nil
	}
	finish := func(error) {}
	if s.onFTSUpgrade != nil {
		finish = s.onFTSUpgrade(ctx, spaceId)
	}
	err = s.rewriteFTS(ctx, tx, coll, indexes)
	if err != nil {
		_ = tx.Rollback() // released before the report, not after it
		if ctx.Err() == nil {
			s.mu.Lock()
			s.ftsRetryAt[spaceId] = time.Now().Add(ftsUpgradeBackoff)
			s.mu.Unlock()
		}
	}
	finish(err)
	if err != nil {
		return false, err
	}
	s.ftsUpgrades.Add(1)
	return true, nil
}

// rewriteFTS is the body of upgradeFTS inside its transaction.
func (s *Store) rewriteFTS(ctx context.Context, tx anystore.WriteTx, coll anystore.Collection, indexes []anystore.IndexInfo) error {
	if err := coll.DropIndex(tx.Context(), ftsIndex); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	mod := query.ModifyFunc(func(a *anyenc.Arena, v *anyenc.Value) (*anyenc.Value, bool, error) {
		d := v.GetStringBytes("data")
		if len(d) == 0 || v.GetInt("chunk") > 0 {
			return v, false, nil
		}
		v.Set(nameField, a.NewString(string(d)))
		v.Del("data")
		return v, true, nil
	})
	if _, err := coll.Find(nameDocFilter).Update(tx.Context(), mod); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := coll.EnsureIndex(tx.Context(), indexes...); err != nil {
		return err
	}
	return tx.Commit()
}

// vectorIndexParams resolves the ANN index strategy. The mode comes from
// ANY_INDEX_VECTOR_MODE (test/ops override) else the configured
// s.vectorMode else the default "ivfsq":
//   - "ivfsq" (DEFAULT) — IVF + scalar quant: cheap, near-flat incremental
//     ingest and physical deletes (churn-friendly), at ~3–4 recall@10
//     below exact. The right default for a local, continuously-written
//     index with bulk imports (docs/search/README.md § index mode).
//   - "btree"/"hnsw" — HNSW graph: recall ≈ exact, but incremental ingest
//     is serial and super-linear (~15–47× slower than IVF on the embed-
//     loop path, growing with N) and deletes tombstone + rebuild. Opt-in
//     for read-heavy / quality-max deployments.
//   - "hybrid" — HNSW + a RAM layer-0 cache (faster search, more RAM).
//   - "bruteforce"/"exact" — no index, exact scan; best recall but O(N)
//     per query (fine for small spaces).
func (s *Store) vectorIndexParams(dim int) *anystore.VectorParams {
	mode := os.Getenv("ANY_INDEX_VECTOR_MODE")
	if mode == "" {
		mode = s.vectorMode
	}
	p := &anystore.VectorParams{
		Field:        "vector",
		Dim:          dim,
		Metric:       anystore.VectorCosine,
		CompactRatio: 0.5,
	}
	switch mode {
	case "btree", "hnsw":
		p.Mode = anystore.VectorModeBTree
	case "hybrid":
		p.Mode = anystore.VectorModeHybrid
		p.HybridCacheVectors = true
	case "bruteforce", "exact":
		p.Mode = anystore.VectorModeBruteForce
		p.CompactRatio = 0 // ignored for brute force
	default: // "", "ivfsq"
		p.Mode = anystore.VectorModeIVFSQ
	}
	return p
}

// EnsureVectorIndex creates the space's vector index once at least one
// embedded doc exists (the default IVF-SQ mode trains quantizers from
// existing docs, so it can't be created empty; the others also wait so the
// first build sees real data). Returns whether the index exists after the
// call. Idempotent and cheap once created (cached). The strategy is chosen
// by vectorIndexParams — default IVF-SQ (cheap incremental ingest,
// churn-friendly); HNSW (btree) is opt-in for higher recall
// (docs/search/README.md § index mode).
func (s *Store) EnsureVectorIndex(ctx context.Context, spaceId string) (bool, error) {
	dim := s.Dim()
	if dim == 0 {
		return false, nil
	}
	s.mu.Lock()
	cached := s.hasVec[spaceId]
	s.mu.Unlock()
	if cached {
		return true, nil
	}

	coll, err := s.spaceColl(ctx, spaceId)
	if err != nil {
		return false, err
	}
	// GetIndexes does not list vector indexes: one built before a restart
	// is found by EnsureIndex, which skips an index of the same definition.
	n, err := coll.Find(vectorPresent).Count(ctx)
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil // nothing to train from yet
	}
	err = coll.EnsureIndex(ctx, anystore.IndexInfo{
		Name:   "vec",
		Kind:   anystore.IndexKindVector,
		Vector: s.vectorIndexParams(dim),
	})
	if err != nil {
		return false, fmt.Errorf("indexer: ensure vector index for %s: %w", spaceId, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil { // as in spaceColl
		return false, err
	}
	s.hasVec[spaceId] = true
	return true, nil
}

// docId is the per-collection primary key of a record's first chunk:
// objectId:dataset:recordId (later chunks append a control-byte suffix,
// chunk.go). The shape makes removal a primary-key range delete at every
// granularity — `objectId:` (object deleted), `objectId:dataset:`
// (type detached), `[id, id+" ")` (record deleted) — and keeps ids unique
// even though recordIds repeat across objects (propIds do). Object ids
// and dataset names are colon-free by construction (CIDs; slug-checked
// names), so prefixes parse unambiguously. Record ids MAY contain
// colons (id:user datasets allow them) — harmless, the record id is
// the last segment.
func docId(objectId, dataset, recordId string) string {
	return objectId + ":" + dataset + ":" + recordId
}

// prefixUpper is the exclusive upper bound for a ':'-terminated id
// prefix: ids are compared bytewise and ';' is ':'+1, so
// [P, P[:len-1]+";") covers exactly the keys starting with P.
func prefixUpper(prefix string) string {
	return prefix[:len(prefix)-1] + ";"
}

// Cursor returns the last indexed ApplySeq for the space (0 = never)
// and the SDK generation that seq belongs to ("" on rows written before
// the generation was tracked, and on a never-indexed space).
func (s *Store) Cursor(ctx context.Context, spaceId string) (uint64, string, error) {
	coll, err := s.db.Collection(ctx, cursorsCollection)
	if err != nil {
		return 0, "", err
	}
	doc, err := coll.FindId(ctx, spaceId)
	if errors.Is(err, anystore.ErrDocNotFound) {
		return 0, "", nil
	}
	if err != nil {
		return 0, "", err
	}
	v := doc.Value()
	return uint64(v.GetInt("seq")), string(v.GetStringBytes("gen")), nil
}

// SetCursor persists the space cursor and the generation it belongs to.
//
// MERGES rather than replaces: an empty generation leaves a stamped one
// in place. A caller reaches the advance loop with no generation in hand
// whenever the boot-time read failed (alignIndex warns and returns) or
// never ran (SyncSpace builds a worker directly) — replacing the row
// there would erase the stamp, and a later SDK store rebuild would then
// pass both re-index triggers unnoticed: the cursor freezes the index on
// a renumbered applySeq axis with no error anywhere.
func (s *Store) SetCursor(ctx context.Context, spaceId string, seq uint64, generation string) error {
	return s.setCursor(ctx, spaceId, seq, generation, false)
}

// AdvanceCursor is SetCursor for a landed page: while the store marks
// text docs pending, every doc the page lands that the upsert rule
// embeds carries the mark or a vector, so the embed field moves with
// the cursor — but only while it is caught up
// with it. A row left behind by a run without an embedder, or by a
// failed sweep, stays behind until a sweep stamps it, so the gap a
// single page cannot vouch for is never papered over (embed_backfill.go).
func (s *Store) AdvanceCursor(ctx context.Context, spaceId string, seq uint64, generation string) error {
	return s.setCursor(ctx, spaceId, seq, generation, s.markPending)
}

func (s *Store) setCursor(ctx context.Context, spaceId string, seq uint64, generation string, marked bool) error {
	coll, err := s.db.Collection(ctx, cursorsCollection)
	if err != nil {
		return err
	}
	mod := query.ModifyFunc(func(a *anyenc.Arena, v *anyenc.Value) (*anyenc.Value, bool, error) {
		if marked && v.GetInt("embed") == v.GetInt("seq") {
			v.Set("embed", a.NewNumberInt(int(seq)))
		}
		v.Set("seq", a.NewNumberInt(int(seq)))
		if generation != "" {
			v.Set("gen", a.NewString(generation))
		}
		return v, true, nil
	})
	_, err = coll.UpsertId(ctx, spaceId, mod)
	return err
}

// Apply lands one advance page in a single write transaction:
// structural prefix deletes first (object deletions / type-detach
// evictions — ':'-terminated id prefixes), then doc deletions — each
// id removes that doc AND every chunk under it (the record range,
// chunk.go; a chunk id has no chunks of its own, so passing one deletes
// exactly it; missing ids are a no-op) — then upserts (full-doc replace
// — a re-written doc goes back to pending until re-embedded). Atomic
// with the page, so eviction can never race the cursor.
//
// A removal WINS over an upsert of the same doc in one page: collectObject
// appends an object-wide prefix delete mid-loop when it finds the object
// tombstoned, by which point earlier chunkers have already queued upserts
// for it. Writing those would resurrect docs of an object nothing will
// ever re-stream, so they are dropped rather than ordered around.
func (s *Store) Apply(ctx context.Context, spaceId string, ups []DocUpsert, dels []string, prefixDels []string) error {
	_, err := s.ApplyPage(ctx, spaceId, ups, dels, prefixDels, nil, nil)
	return err
}

// ApplyPage is Apply plus the page's link ops, landed on the link
// collection in the same transaction (links_store.go): the shared
// structural prefixes evict edges as they evict text docs, while
// textPrefixDels evict text docs only (a runtime dataset that lost its
// search mapping but keeps link fields). Returns the target keys whose
// edge set changed (the liveness signal).
func (s *Store) ApplyPage(ctx context.Context, spaceId string, ups []DocUpsert, dels []string, prefixDels, textPrefixDels []string, links *LinkOps) ([]string, error) {
	return s.applyPage(ctx, spaceId, ups, dels, prefixDels, textPrefixDels, links, nil)
}

// ApplyPageMarked is ApplyPage that also returns the docs the page left
// newly pending: its own, and the windows of a renamed object.
func (s *Store) ApplyPageMarked(ctx context.Context, spaceId string, ups []DocUpsert, dels []string, prefixDels, textPrefixDels []string, links *LinkOps) (touched, marked []string, err error) {
	touched, err = s.applyPage(ctx, spaceId, ups, dels, prefixDels, textPrefixDels, links, &marked)
	if err != nil {
		return touched, nil, err
	}
	return touched, marked, nil
}

func (s *Store) applyPage(ctx context.Context, spaceId string, ups []DocUpsert, dels []string, prefixDels, textPrefixDels []string, links *LinkOps, marked *[]string) ([]string, error) {
	mark := func(id string) {
		if marked != nil {
			*marked = append(*marked, id)
		}
	}
	if len(ups) == 0 && len(dels) == 0 && len(prefixDels) == 0 && len(textPrefixDels) == 0 && links.empty() {
		return nil, nil
	}
	coll, err := s.spaceColl(ctx, spaceId)
	if err != nil {
		return nil, err
	}
	linksColl, err := s.linksColl(ctx, spaceId)
	if err != nil {
		return nil, err
	}
	tx, err := coll.WriteTx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck — no-op after Commit

	// Objects whose name this page changes. Read before the writes: a
	// name entry is re-streamed with every change to its object, so only
	// a stored name that differs counts.
	var renamed []string
	if s.embedTitles && s.markPending {
		storedName := func(objectId string) (string, error) {
			doc, err := coll.FindId(tx.Context(), objectId+nameDocSuffix)
			if errors.Is(err, anystore.ErrDocNotFound) {
				return "", nil
			}
			if err != nil {
				return "", err
			}
			return string(doc.Value().GetStringBytes(nameField)), nil
		}
		names := map[string]string{} // the name each object ends the page with
		for _, id := range dels {
			if objectId, ok := strings.CutSuffix(id, nameDocSuffix); ok {
				names[objectId] = ""
			}
		}
		for _, up := range ups {
			if isNameDoc(up.Entry) && up.Chunk == 0 {
				names[up.Entry.ObjectId] = up.Entry.Data
			}
		}
		for objectId, name := range names {
			old, err := storedName(objectId)
			if err != nil {
				return nil, err
			}
			if old != name {
				renamed = append(renamed, objectId)
			}
		}
	}
	for _, p := range append(append([]string(nil), prefixDels...), textPrefixDels...) {
		// Find joins the open tx via tx.Context(); the id range drives
		// the primary btree directly, and Delete cleans FTS + vector
		// entries per doc. Empty range = one seek, idempotent.
		idRange := query.And{
			query.Key{Path: idPath, Filter: query.NewComp(query.CompOpGte, p)},
			query.Key{Path: idPath, Filter: query.NewComp(query.CompOpLt, prefixUpper(p))},
		}
		if _, err := coll.Find(idRange).Delete(tx.Context()); err != nil {
			return nil, err
		}
	}

	for _, id := range dels {
		idRange := query.And{
			query.Key{Path: idPath, Filter: query.NewComp(query.CompOpGte, id)},
			query.Key{Path: idPath, Filter: query.NewComp(query.CompOpLt, recordUpper(id))},
		}
		if _, err := coll.Find(idRange).Delete(tx.Context()); err != nil {
			return nil, err
		}
	}

	gone := newRemovals(dels, append(append([]string(nil), prefixDels...), textPrefixDels...))
	arena := &anyenc.Arena{}
	for _, up := range ups {
		e := up.Entry
		id := chunkDocId(docId(e.ObjectId, e.Dataset, e.RecordId), up.Chunk)
		if gone.covers(id) {
			continue
		}
		doc := arena.NewObject()
		doc.Set("id", arena.NewString(id))
		doc.Set("scope", arena.NewString(e.Scope))
		doc.Set("objectId", arena.NewString(e.ObjectId))
		doc.Set("dataset", arena.NewString(e.Dataset))
		doc.Set("recordId", arena.NewString(e.RecordId))
		if up.Chunk > 0 {
			doc.Set("chunk", arena.NewNumberInt(up.Chunk))
		}
		if isNameDoc(e) && up.Chunk == 0 {
			doc.Set(nameField, arena.NewString(e.Data))
		} else {
			doc.Set("data", arena.NewString(e.Data))
		}
		doc.Set("title", arena.NewString(e.Title)) // BM25F boosted field (may be "")
		doc.Set("hash", arena.NewString(docHash(e.Data, e.Title)))
		doc.Set("applySeq", arena.NewNumberInt(int(e.ApplySeq)))
		switch {
		case up.Vector != nil:
			doc.Set("vector", arena.NewVectorF32(up.Vector))
		case s.markPending && shouldEmbed(e):
			// Awaiting embedding — marked even while the embedder is
			// down or its dimension unknown, so outages freeze the
			// vector pipeline without losing work. Empty-text docs have
			// nothing to embed and stay vector-less.
			doc.Set("pending", arena.NewNumberInt(1))
			mark(id)
		}
		if err := coll.UpsertOne(tx.Context(), doc); err != nil {
			return nil, err
		}
	}
	{
		// The name is part of the prompt of the object's editor windows:
		// their vectors are stale. They keep serving until re-embedded.
		for _, objectId := range renamed {
			p := objectId + ":"
			idRange := query.And{
				query.Key{Path: idPath, Filter: query.NewComp(query.CompOpGte, p)},
				query.Key{Path: idPath, Filter: query.NewComp(query.CompOpLt, prefixUpper(p))},
			}
			if _, err := coll.Find(idRange).Update(tx.Context(), remarkPending(mark)); err != nil {
				return nil, err
			}
		}
	}
	touched, err := s.applyLinks(tx.Context(), linksColl, prefixDels, links)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return touched, nil
}

// remarkPending puts an embedded doc that embeds under its object's
// name back in the embed queue, keeping its vector until the new one
// lands, and tells marked its id.
func remarkPending(marked func(id string)) query.Modifier {
	return query.ModifyFunc(func(a *anyenc.Arena, v *anyenc.Value) (*anyenc.Value, bool, error) {
		if v.Get("vector") == nil || v.Get("pending") != nil {
			return v, false, nil
		}
		id := string(v.GetStringBytes("id"))
		if _, titled := titledDoc(id); !titled {
			return v, false, nil
		}
		v.Set("pending", a.NewNumberInt(1))
		marked(id)
		return v, true, nil
	})
}

// removals indexes one page's deletions so an upsert can be tested in
// constant time. A page carries thousands of each on the cold path — the
// prop chunker yields an entry per catalog property per object, and every
// valueless one is a record delete — so a scan per upsert would be
// quadratic.
type removals struct {
	records  map[string]struct{} // base (or chunk) ids; a base covers its chunks
	prefixes map[string]struct{} // structural prefixes, ':'-terminated
}

func newRemovals(dels, prefixDels []string) removals {
	r := removals{}
	if len(dels) > 0 {
		r.records = make(map[string]struct{}, len(dels))
		for _, d := range dels {
			r.records[d] = struct{}{}
		}
	}
	if len(prefixDels) > 0 {
		r.prefixes = make(map[string]struct{}, len(prefixDels))
		for _, p := range prefixDels {
			r.prefixes[p] = struct{}{}
		}
	}
	return r
}

// covers reports whether the page removes the doc with this id: a record
// range (the base doc plus its chunk suffixes) or a structural prefix.
// collectObject only ever queues prefixes of two shapes — the whole
// object (`obj:`) or one of its datasets (`obj:dataset:`) — so both
// candidates are derived from the id instead of scanned for. A doc id is
// `objectId:dataset:recordId`, and only the recordId tail may itself
// contain ':'.
func (r removals) covers(id string) bool {
	if len(r.records) > 0 {
		if _, ok := r.records[id]; ok {
			return true
		}
		if base := recordBase(id); base != id {
			if _, ok := r.records[base]; ok {
				return true
			}
		}
	}
	if len(r.prefixes) == 0 {
		return false
	}
	obj := strings.IndexByte(id, ':')
	if obj < 0 {
		return false
	}
	if _, ok := r.prefixes[id[:obj+1]]; ok {
		return true
	}
	ds := strings.IndexByte(id[obj+1:], ':')
	if ds < 0 {
		return false
	}
	_, ok := r.prefixes[id[:obj+1+ds+1]]
	return ok
}

// minPropEmbedBytes gates the vector leg for prop-dataset docs: entries
// shorter than this (bytes) are never marked pending and stay FTS-only.
// Short name-like strings embed into a compressed cosine band (~0.55-0.62
// against relevant and irrelevant queries alike — the minVectorSim
// finding, docs/search/README.md), so they fill vector top-N slots
// without discriminating; BM25 is the right retrieval for lexical
// labels. Scoped to the prop dataset — content datasets embed regardless
// of length. Byte count, not runes: non-ASCII text trips the gate
// earlier, erring toward embedding.
const minPropEmbedBytes = 64

// shouldEmbed reports whether an entry's text belongs in the vector
// leg: non-empty, not props scope (FTS-only by design — see
// index.ScopeProps), and — for prop-dataset docs — at least
// minPropEmbedBytes (so short names/descriptions stay lexical while
// long descriptions and scope-overridden values still embed).
func shouldEmbed(e index.IndexEntry) bool {
	return embedRule(e.Scope, e.Dataset, len(e.Data))
}

// embedRule is shouldEmbed over the fields a stored doc keeps: the
// backfill sweep applies it to docs it did not see land.
func embedRule(scope, dataset string, textBytes int) bool {
	if textBytes == 0 || scope == index.ScopeProps {
		return false
	}
	return dataset != index.DatasetProp || textBytes >= minPropEmbedBytes
}

// docHash is the content hash stored alongside each index doc. The
// indexer uses it to (a) diff a reconciled doc set against what is stored
// — deleting vanished docs, upserting changed ones, leaving unchanged
// ones (and their vectors) untouched — and (b) skip re-embedding a
// per-record doc that re-streamed without its indexed text changing
// (e.g. a memory item whose accessCount bumped, a chat message that got a
// reaction). 64-bit FNV-1a, hex-encoded so it round-trips through
// any-store as an exact string (no float-precision risk of a numeric).
//
// It covers Title as well as Data: a title-only edit changes the text of
// chunks past the first (they carry the re-prefixed title) but not of
// chunk 0, so hashing Data alone would refresh the tail and leave chunk 0
// serving the old title in its BM25F field — one record indexed under two
// titles.
func docHash(data, title string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(data))
	_, _ = h.Write([]byte{0x1f})
	_, _ = h.Write([]byte(title))
	return strconv.FormatUint(h.Sum64(), 16)
}

// DocHashes returns id→hash for every stored doc under the id prefix
// (objectId:dataset:). The reconcile diff uses it to find vanished and
// changed docs without trusting the chunker to enumerate deletions.
func (s *Store) DocHashes(ctx context.Context, spaceId, idPrefix string) (map[string]string, error) {
	coll, err := s.spaceColl(ctx, spaceId)
	if err != nil {
		return nil, err
	}
	idRange := query.And{
		query.Key{Path: idPath, Filter: query.NewComp(query.CompOpGte, idPrefix)},
		query.Key{Path: idPath, Filter: query.NewComp(query.CompOpLt, prefixUpper(idPrefix))},
	}
	return collectHashes(ctx, coll, idRange)
}

// DocHashesByRecords returns id→hash for every chunk doc of the given
// record ids (base doc ids, chunk.go) — one primary-key range seek per
// record. The incremental stream path diffs a re-streamed record's new
// chunk set against it.
func (s *Store) DocHashesByRecords(ctx context.Context, spaceId string, bases []string) (map[string]string, error) {
	if len(bases) == 0 {
		return map[string]string{}, nil
	}
	coll, err := s.spaceColl(ctx, spaceId)
	if err != nil {
		return nil, err
	}
	// One query per record. An Or of the ranges looks cheaper but is not:
	// And keeps only its first contributing conjunct in IndexBounds and Or
	// does not tighten, so the combined filter yields NO primary-key
	// bounds and every call degrades to a full collection scan (measured
	// 416x slower over 64 records of a 20k-doc space).
	out := make(map[string]string, len(bases))
	for _, base := range bases {
		got, err := collectHashes(ctx, coll, query.And{
			query.Key{Path: idPath, Filter: query.NewComp(query.CompOpGte, base)},
			query.Key{Path: idPath, Filter: query.NewComp(query.CompOpLt, recordUpper(base))},
		})
		if err != nil {
			return nil, err
		}
		maps.Copy(out, got)
	}
	return out, nil
}

func collectHashes(ctx context.Context, coll anystore.Collection, filter query.Filter) (map[string]string, error) {
	iter, err := coll.Find(filter).Iter(ctx)
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	out := map[string]string{}
	for iter.Next() {
		doc, err := iter.Doc()
		if err != nil {
			return nil, err
		}
		v := doc.Value()
		out[string(v.GetStringBytes("id"))] = string(v.GetStringBytes("hash"))
	}
	return out, iter.Err()
}

// DropSpace removes the space's collection, cursor and passed-over
// objects (space deleted or left).
func (s *Store) DropSpace(ctx context.Context, spaceId string) error {
	s.mu.Lock()
	delete(s.colls, spaceId)
	delete(s.hasVec, spaceId)
	s.mu.Unlock()

	coll, err := s.db.Collection(ctx, spaceId)
	if err != nil {
		return err
	}
	if err := coll.Drop(ctx); err != nil {
		return err
	}
	if err := s.dropLinks(ctx, spaceId); err != nil {
		return err
	}
	cursors, err := s.db.Collection(ctx, cursorsCollection)
	if err != nil {
		return err
	}
	if err := cursors.DeleteId(ctx, spaceId); err != nil && !errors.Is(err, anystore.ErrDocNotFound) {
		return err
	}
	passed, err := s.PassedOver(ctx, spaceId)
	if err != nil {
		return err
	}
	return s.SetPassedOver(ctx, spaceId, nil, slices.Collect(maps.Keys(passed)))
}

// Static filter pieces — query filters are immutable once built and
// safe for concurrent use, so the constant ones are built exactly once.
var (
	idPath        = []string{"id"}
	scopePath     = []string{"scope"}
	objectIdPath  = []string{"objectId"}
	pendingEqOne  = query.Key{Path: []string{"pending"}, Filter: query.NewComp(query.CompOpEq, 1)}
	vectorPresent = query.Key{Path: []string{"vector"}, Filter: query.Exists{}}
)

// objectIdIndex names the range index on objectId; probeBoost is the
// cost subtracted from a plan seeking it when a leg asks for the probe
// — large enough to win over any beam or posting walk.
const (
	objectIdIndex = "objectId"
	probeBoost    = 1 << 30
)

// objectIdIn builds the filter's residual: `objectId $in ids`.
func objectIdIn(ids []string) query.Filter {
	arena := &anyenc.Arena{}
	vals := make([]*anyenc.Value, len(ids))
	for i, id := range ids {
		vals[i] = arena.NewString(id)
	}
	return query.Key{Path: objectIdPath, Filter: query.NewInValue(vals...)}
}

// scopeKey builds the optional residual scope filter ($in over the
// scope field). Nil when no scopes are requested.
func scopeKey(scopes []string) query.Filter {
	if len(scopes) == 0 {
		return nil
	}
	arena := &anyenc.Arena{}
	vals := make([]*anyenc.Value, len(scopes))
	for i, sc := range scopes {
		vals[i] = arena.NewString(sc)
	}
	return query.Key{Path: scopePath, Filter: query.NewInValue(vals...)}
}

// SearchFTS runs the BM25 leg. Hits come back ranked by descending
// score; docs with empty data never match (nothing was indexed).
func (s *Store) SearchFTS(ctx context.Context, spaceId, q string, scopes []string, limit int) ([]Hit, error) {
	return s.SearchFTSQuery(ctx, spaceId, FTSQuery{Query: q}, scopes, limit)
}

// FTSQuery is the full-text query spec. Query is the `$search` string —
// phrases ("..."), prefixes (foo*, "foo bar"*) and anchors (^foo) in it
// are honored by the engine. DefaultAnd makes bare terms required (AND)
// instead of OR. Require / Exclude are extra must / must-not terms
// ($require / $exclude); each may itself be a phrase or prefix. Fields
// scopes every clause to those index fields ($fields; nil = all).
type FTSQuery struct {
	Query      string
	DefaultAnd bool
	Require    []string
	Exclude    []string
	Fields     []string
}

// SearchFTSQuery runs the BM25(F) leg with full operator support and
// returns the first limit hits in rank order (0 = every match).
func (s *Store) SearchFTSQuery(ctx context.Context, spaceId string, fq FTSQuery, scopes []string, limit int) ([]Hit, error) {
	cur, err := s.openFTS(ctx, spaceId, fq, scopes, nil)
	if err != nil {
		return nil, err
	}
	defer cur.Close()
	var out []Hit
	for limit <= 0 || len(out) < limit {
		h, ok, err := cur.Next()
		if err != nil {
			return nil, err
		}
		if !ok {
			break
		}
		out = append(out, h)
	}
	return out, nil
}

// ftsCursor streams the BM25(F) leg's hits in rank order. any-store
// accumulates and sorts every match before the first Next whatever the
// Limit — a Limit only wraps a LimitIter, and on this collection cannot
// change the plan (no bounded secondary index, no pk bounds) — and
// materializes rows only as they are pulled, so a caller reads exactly
// as deep as it needs and Close is O(1) at any point (BenchmarkCutoff,
// TestIteratorEarlyCloseNoLeak). The cursor holds a
// read tx — a reader slot, a page cache, a WAL read-mark — until Close:
// pull, then close; never park one across another store call.
type ftsCursor struct {
	iter anystore.Iterator
}

// openFTS starts the lexical leg: the shoulds parsed from Query plus
// the required / excluded terms (each parsed so phrases / prefixes
// work), optionally restricted to scopes and to a residual (the
// filter's `objectId $in`, objectIdIn) — the planner decides whether
// the residual drives a probe over the objectId index or trails the
// posting walk.
func (s *Store) openFTS(ctx context.Context, spaceId string, fq FTSQuery, scopes []string, residual query.Filter) (*ftsCursor, error) {
	coll, err := s.spaceCollRead(ctx, spaceId)
	if errors.Is(err, errNoIndex) {
		return &ftsCursor{}, nil
	}
	if err != nil {
		return nil, err
	}
	text := query.Text{Search: fq.Query, DefaultAnd: fq.DefaultAnd, Fields: fq.Fields}
	if len(fq.Require) > 0 || len(fq.Exclude) > 0 {
		clauses := query.ParseTextSearch(fq.Query)
		clauses = appendClauses(clauses, fq.Require, query.TextMust)
		clauses = appendClauses(clauses, fq.Exclude, query.TextMustNot)
		text.Clauses = clauses
	}
	var filter query.Filter = text
	if sk := scopeKey(scopes); sk != nil {
		filter = query.And{filter, sk}
	}
	if residual != nil {
		filter = query.And{filter, residual}
	}
	iter, err := coll.Find(filter).Iter(ctx)
	if err != nil {
		return nil, err
	}
	return &ftsCursor{iter: iter}, nil
}

// Next yields the next hit in rank order; ok is false once the leg is
// exhausted. A cursor over a never-indexed space has no iterator and
// is exhausted at once.
func (c *ftsCursor) Next() (Hit, bool, error) {
	if c.iter == nil || !c.iter.Next() {
		if c.iter == nil {
			return Hit{}, false, nil
		}
		return Hit{}, false, c.iter.Err()
	}
	doc, err := c.iter.Doc()
	if err != nil {
		return Hit{}, false, err
	}
	return hitFromDoc(doc.Value(), c.iter.Score()), true, nil
}

// Close releases the read tx.
func (c *ftsCursor) Close() error {
	if c.iter == nil {
		return nil
	}
	return c.iter.Close()
}

// FilterTerms keeps only the hits that satisfy the Require / Exclude
// terms — the same $require / $exclude semantics SearchFTSQuery applies
// to the lexical leg, re-checked against the FTS index for hits that
// arrived some other way (the vector leg). One indexed query restricted
// to the hits' doc ids: any-store costs the pk restriction against the
// posting lists and probes the text index per candidate when that is
// cheaper (any-store v2.0.1 — before it, the $text predicate always
// drove and this cost the term's whole posting list). The analyzer
// decides "contains", so a phrase or prefix term behaves exactly as it
// does in the lexical leg. Nothing to enforce (no terms, no hits)
// returns hits unchanged.
//
// Negated clauses only tombstone docs a positive clause already scored,
// so an exclude-only filter is run inverted: match the excluded terms as
// shoulds and drop whatever comes back.
func (s *Store) FilterTerms(ctx context.Context, spaceId string, hits []Hit, require, exclude []string) ([]Hit, error) {
	if len(hits) == 0 || (len(require) == 0 && len(exclude) == 0) {
		return hits, nil
	}
	coll, err := s.spaceCollRead(ctx, spaceId)
	if err != nil {
		return nil, err // the hits came from this collection, so it exists
	}
	arena := &anyenc.Arena{}
	ids := make([]*anyenc.Value, len(hits))
	for i, h := range hits {
		ids[i] = arena.NewString(hitDocId(h))
	}
	var clauses []query.TextClause
	keepMatched := len(require) > 0
	if keepMatched {
		clauses = appendClauses(clauses, require, query.TextMust)
		clauses = appendClauses(clauses, exclude, query.TextMustNot)
	} else {
		clauses = appendClauses(clauses, exclude, query.TextShould)
	}
	filter := query.And{
		query.Text{Clauses: clauses},
		query.Key{Path: idPath, Filter: query.NewInValue(ids...)},
	}
	iter, err := coll.Find(filter).Limit(uint(len(hits))).Iter(ctx)
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	matched := map[string]bool{}
	for iter.Next() {
		doc, err := iter.Doc()
		if err != nil {
			return nil, err
		}
		matched[string(doc.Value().GetStringBytes("id"))] = true
	}
	if err := iter.Err(); err != nil {
		return nil, err
	}
	out := make([]Hit, 0, len(hits))
	for _, h := range hits {
		if matched[hitDocId(h)] == keepMatched {
			out = append(out, h)
		}
	}
	return out, nil
}

// hitDocId is the primary key of the doc a hit came from — the record's
// base id plus its chunk suffix (chunk.go).
func hitDocId(h Hit) string {
	return chunkDocId(docId(h.ObjectId, h.Dataset, h.RecordId), h.Chunk)
}

// appendClauses parses each term (so phrase/prefix syntax is honored) and
// appends it with the given boolean role.
func appendClauses(dst []query.TextClause, terms []string, op query.TextOp) []query.TextClause {
	for _, t := range terms {
		for _, c := range query.ParseTextSearch(t) {
			c.Op = op
			dst = append(dst, c)
		}
	}
	return dst
}

// SearchVector runs the ANN leg: nearest-first by cosine distance.
// Score is folded to similarity (1 - distance) so "higher = better"
// holds across legs. While the vector pipeline is frozen (dimension
// never learned, or no embedded docs in the space yet) it returns no
// hits rather than erroring — search degrades, never breaks.
//
// minSim is the cosine-similarity floor: hits at or below it are dropped.
// The effective floor is max(minSim, smallest-positive) — a similarity
// must always be > 0 (cosine distance < 1) to carry any signal.
func (s *Store) SearchVector(ctx context.Context, spaceId string, vec []float32, scopes []string, limit int, minSim float64) ([]Hit, error) {
	hits, _, err := s.searchVector(ctx, spaceId, vec, scopes, limit, minSim, nil, false)
	return hits, err
}

// searchVector is SearchVector plus n, the number of rows the index
// returned BEFORE the similarity floor: n < limit means the ANN's reach
// is spent — the probed IVF cells (~4√N docs at nprobe 16), or under a
// scope residual the beam any-store sizes from K — and len(hits) < n
// means the floor trimmed the far tail. A caller widening K reads both
// (vectorStop).
//
// hint forces the planner's probe over the objectId index (a residual
// must be present): the candidates are read from the index and scored
// exactly, instead of hoping the ANN beam reaches them. Meant for a
// small residual, where the store's own cost model keeps the beam.
func (s *Store) searchVector(ctx context.Context, spaceId string, vec []float32, scopes []string, limit int, minSim float64, residual query.Filter, hint bool) (hits []Hit, n int, err error) {
	if s.Dim() == 0 {
		return nil, 0, nil
	}
	coll, err := s.spaceCollRead(ctx, spaceId)
	if errors.Is(err, errNoIndex) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	// $k bounds the result set; the scope filter is applied before the
	// cut-to-k, so every returned hit is in scope.
	var filter query.Filter = query.Key{Path: []string{"vector"}, Filter: query.NewKnn(vec, limit)}
	if sk := scopeKey(scopes); sk != nil {
		filter = query.And{filter, sk}
	}
	if residual != nil {
		filter = query.And{filter, residual}
	}
	q := coll.Find(filter)
	if hint && residual != nil {
		q = q.IndexHint(anystore.IndexHint{IndexName: objectIdIndex, Boost: probeBoost})
	}
	iter, err := q.Iter(ctx)
	if errors.Is(err, anystore.ErrNoVectorIndex) {
		// Nothing embedded yet. A search never creates the index (it
		// would take the write lock); the embed loop does.
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer iter.Close()
	hits, err = collectHits(iter, func(it anystore.Iterator) float64 { return 1 - float64(it.Distance()) })
	if err != nil {
		return nil, 0, err
	}
	n = len(hits)
	// Noise floor: ANN always returns the k nearest, however far. Drop
	// non-positive similarity (cosine distance >= 1 — orthogonal or
	// worse): such hits carry no signal and only pollute fusion when
	// nothing real matched. minSim raises the floor above 0 when
	// configured (chunker-hybrid-search-report § 5.3).
	floor := max(0.0, minSim)
	out := hits[:0]
	for _, h := range hits {
		if h.Score > floor {
			out = append(out, h)
		}
	}
	return out, n, nil
}

func collectHits(iter anystore.Iterator, score func(anystore.Iterator) float64) ([]Hit, error) {
	var out []Hit
	for iter.Next() {
		doc, err := iter.Doc()
		if err != nil {
			return nil, err
		}
		out = append(out, hitFromDoc(doc.Value(), score(iter)))
	}
	return out, iter.Err()
}

// hitFromDoc copies a row's fields out of the iterator-owned value.
func hitFromDoc(v *anyenc.Value, score float64) Hit {
	return Hit{
		Scope:    string(v.GetStringBytes("scope")),
		ObjectId: string(v.GetStringBytes("objectId")),
		Dataset:  string(v.GetStringBytes("dataset")),
		RecordId: string(v.GetStringBytes("recordId")),
		Chunk:    v.GetInt("chunk"),
		Data:     docText(v),
		Score:    score,
	}
}

// docText is a stored doc's indexed text: `data`, or `name` for the
// object's name doc (isNameDoc).
func docText(v *anyenc.Value) string {
	if d := v.GetStringBytes("data"); len(d) > 0 {
		return string(d)
	}
	return string(v.GetStringBytes(nameField))
}

// Pending returns up to limit docs awaiting embedding (only docs with
// non-empty text ever carry the pending mark — see Apply).
func (s *Store) Pending(ctx context.Context, spaceId string, limit int) (ids []string, texts []string, err error) {
	return s.PendingAfter(ctx, spaceId, "", limit)
}

// PendingAfter is Pending past the doc id after, in id order: a drain
// that leaves docs behind pages on from the last one it read.
func (s *Store) PendingAfter(ctx context.Context, spaceId, after string, limit int) (ids []string, texts []string, err error) {
	coll, err := s.spaceColl(ctx, spaceId)
	if err != nil {
		return nil, nil, err
	}
	var cond query.Filter = pendingEqOne
	if after != "" {
		cond = query.And{pendingEqOne, query.Key{Path: idPath, Filter: query.NewComp(query.CompOpGt, after)}}
	}
	iter, err := coll.Find(cond).Sort("id").Limit(uint(limit)).Iter(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer iter.Close()
	for iter.Next() {
		doc, err := iter.Doc()
		if err != nil {
			return nil, nil, err
		}
		v := doc.Value()
		ids = append(ids, string(v.GetStringBytes("id")))
		texts = append(texts, docText(v))
	}
	return ids, texts, iter.Err()
}

// PendingByIds returns, of the docs named, those that await embedding,
// each once and in the order given, with their texts.
func (s *Store) PendingByIds(ctx context.Context, spaceId string, want []string) (ids []string, texts []string, err error) {
	coll, err := s.spaceColl(ctx, spaceId)
	if err != nil {
		return nil, nil, err
	}
	seen := make(map[string]struct{}, len(want))
	for _, id := range want {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		doc, err := coll.FindId(ctx, id)
		if errors.Is(err, anystore.ErrDocNotFound) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if v := doc.Value(); v.GetInt("pending") == 1 {
			ids = append(ids, id)
			texts = append(texts, docText(v))
		}
	}
	return ids, texts, nil
}

// DocTitles returns, for each doc id, the name it embeds under — its
// object's for an editor window, "" for an unnamed object or any other
// doc — when documents embed under names; nil otherwise.
func (s *Store) DocTitles(ctx context.Context, spaceId string, ids []string) ([]string, error) {
	if !s.embedTitles || len(ids) == 0 {
		return nil, nil
	}
	coll, err := s.spaceColl(ctx, spaceId)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	titles := make([]string, len(ids))
	for i, id := range ids {
		objectId, titled := titledDoc(id)
		if !titled {
			continue
		}
		name, ok := names[objectId]
		if !ok {
			doc, err := coll.FindId(ctx, docId(objectId, index.DatasetProp, index.NamePropRecordId))
			switch {
			case err == nil:
				name = string(doc.Value().GetStringBytes(nameField))
			case !errors.Is(err, anystore.ErrDocNotFound):
				return nil, err
			}
			names[objectId] = name
		}
		titles[i] = name
	}
	return titles, nil
}

// PendingCount reports how many docs still await embedding — the
// denominator for embed-progress reporting (rides the sparse pending
// index, so it stays cheap).
func (s *Store) PendingCount(ctx context.Context, spaceId string) (int, error) {
	coll, err := s.spaceColl(ctx, spaceId)
	if err != nil {
		return 0, err
	}
	return coll.Find(pendingEqOne).Count(ctx)
}

// SetVectors lands vectors by doc id alone, whatever text the docs hold
// now — only for a caller that races no writer. Update-only: a doc
// deleted since is skipped, not resurrected.
func (s *Store) SetVectors(ctx context.Context, spaceId string, ids []string, vecs [][]float32) error {
	_, err := s.SetTitledVectors(ctx, spaceId, ids, nil, nil, vecs)
	return err
}

// SetTitledVectors lands, in one write transaction, vectors embedded from
// texts (as Pending read them; nil = any text) under titles (as DocTitles
// did; nil = none), and returns how many docs took one. A doc rewritten,
// renamed or deleted since is skipped and stays as that write left it.
func (s *Store) SetTitledVectors(ctx context.Context, spaceId string, ids, texts, titles []string, vecs [][]float32) (landed int, err error) {
	if len(ids) != len(vecs) || (texts != nil && len(texts) != len(ids)) || (titles != nil && len(titles) != len(ids)) {
		return 0, fmt.Errorf("indexer: SetVectors: %d ids, %d vectors, %d texts, %d titles", len(ids), len(vecs), len(texts), len(titles))
	}
	coll, err := s.spaceColl(ctx, spaceId)
	if err != nil {
		return 0, err
	}
	tx, err := coll.WriteTx(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck

	names := map[string]string{}
	for i, id := range ids {
		if objectId, titled := titledDoc(id); titles != nil && titled {
			name, ok := names[objectId]
			if !ok {
				doc, err := coll.FindId(tx.Context(), objectId+nameDocSuffix)
				switch {
				case err == nil:
					name = string(doc.Value().GetStringBytes(nameField))
				case !errors.Is(err, anystore.ErrDocNotFound):
					return 0, err
				}
				names[objectId] = name
			}
			if name != titles[i] {
				continue
			}
		}
		vec := vecs[i]
		mod := query.ModifyFunc(func(a *anyenc.Arena, v *anyenc.Value) (*anyenc.Value, bool, error) {
			// The doc's text as the transaction sees it: a rewrite
			// committed after Pending read it makes the vector stale.
			if texts != nil && docText(v) != texts[i] {
				return v, false, nil
			}
			v.Set("vector", a.NewVectorF32(vec))
			v.Del("pending")
			return v, true, nil
		})
		res, err := coll.UpdateId(tx.Context(), id, mod)
		if err != nil && !errors.Is(err, anystore.ErrDocNotFound) {
			return 0, err
		}
		landed += res.Modified
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return landed, nil
}
