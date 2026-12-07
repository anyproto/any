package index

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/anyproto/any-store/v2/anyenc"
	"github.com/anyproto/any-store/v2/query"

	"github.com/anyproto/any-sync-sdk/space"
)

// DatasetSchemaVirtual is the SchemaChunker's VIRTUAL Dataset() name.
// Never used in doc ids — every entry carries its real runtime dataset
// name — but it must stay unique among chunkers, and (like DatasetProp)
// reserved against user dataset names so runtime doc ids can't collide
// with a chunker's namespace.
const DatasetSchemaVirtual = "schema"

// SchemaChunker indexes records of RUNTIME-DEFINED datasets by their
// schema's x-search {title, text, scope} mapping: one registered
// chunker covers every dataset any type in the space declares with a
// search annotation. Entries carry the real dataset name (doc ids
// objectId:<dataset>:<recordId>) under the declared scope — absent
// defaults to "basic" (runtime dataset records are user content on
// par with editor blocks), an invalid slug makes the dataset
// unsearchable (a broken override must not silently land in the
// default scope — the resolveIndexedProp stance).
//
// Unlike PropChunker there is NO catalog TTL cache: Space.Datasets()
// is an atomic in-memory snapshot the SDK refreshes synchronously when
// a definitions change applies, so a fresh read is never stale relative
// to the applySeq window being processed — and a cached one could skip
// records in the primary define-then-write flow while the cursor
// advances past them.
//
// It implements DynamicChunker: per object, datasets whose owning type
// is not attached are structurally evicted by the worker (the
// DetachType path), and dataset names that vanish from the catalog
// (definition removed) are remembered for the process lifetime and
// evicted the same way as objects get dirty. Restart drops the retired
// set — stale docs of a removed definition survive until a boot-time
// sweep exists (docs/13-index.md § Removal semantics).
type SchemaChunker struct {
	mu   sync.Mutex
	skip map[string]bool // static + virtual dataset names, never treated as runtime
	// known / retired: per space, dataset names seen in the catalog and
	// names that later vanished from it (definition removed).
	known   map[string]map[string]bool
	retired map[string]map[string]bool
	// pending: per space, the catalog resolved by the last EvictDatasets,
	// handed to the paired ChunksSince (the worker calls them
	// back-to-back per object) so one advance step costs one resolve,
	// not two. One-shot: ChunksSince consumes it; an unpaired call
	// resolves fresh. Safe because each space has a single advance
	// goroutine.
	pending map[string]*schemaCatalog
}

// schemaCatalog is one resolved catalog snapshot.
type schemaCatalog struct {
	searchable []schemaDataset
	// unsearchable: runtime names in the catalog WITHOUT a usable
	// x-search mapping. Always evicted — covers a cleared/removed
	// x-search annotation (previously indexed docs would otherwise go
	// stale forever); for the never-searchable majority the prefix
	// delete is an idempotent single seek.
	unsearchable []string
}

// schemaDataset is one resolved runtime dataset with a search mapping.
// textFields holds the mapped text keys in declaration order (the
// `text` leaf is a bare field key or an array of keys).
type schemaDataset struct {
	// linkFields: field → link marker mode (LinkMode) for every field
	// whose descriptor carries references. A dataset with link fields
	// and no search mapping is streamed for its edges only.
	linkFields map[string]string

	name       string
	typeId     string
	titleField string
	scope      string
	textFields []string
	// searchable: an x-search mapping is declared (text docs are
	// produced); shared: records are read under `<objectId>/<recordId>`.
	searchable bool
	shared     bool
}

// NewSchemaChunker constructs the chunker. staticDatasets are the
// compiled-in dataset names (indexed or not) to never treat as runtime;
// the virtual chunker names are always skipped on top of them.
func NewSchemaChunker(staticDatasets ...string) *SchemaChunker {
	skip := map[string]bool{DatasetProp: true, DatasetSchemaVirtual: true}
	for _, name := range staticDatasets {
		skip[name] = true
	}
	return &SchemaChunker{
		skip:    skip,
		known:   map[string]map[string]bool{},
		retired: map[string]map[string]bool{},
		pending: map[string]*schemaCatalog{},
	}
}

func (c *SchemaChunker) Dataset() string { return DatasetSchemaVirtual }
func (c *SchemaChunker) TypeId() string  { return "" } // self-gated per dataset

// resolve returns the space's current catalog and, as a side effect,
// folds catalog disappearances into the retired set.
func (c *SchemaChunker) resolve(sp space.Space) *schemaCatalog {
	searchable, unsearchable := parseSchemaDatasets(sp.Datasets(), c.skip)
	allNames := make([]string, 0, len(searchable)+len(unsearchable))
	for _, ds := range searchable {
		allNames = append(allNames, ds.name)
	}
	allNames = append(allNames, unsearchable...)
	c.trackRetired(sp.Id(), allNames)
	return &schemaCatalog{searchable: searchable, unsearchable: unsearchable}
}

// parseSchemaDatasets splits a catalog snapshot into the searchable
// runtime datasets (x-search declared) and the unsearchable runtime
// name set. Runtime entries are the type-owned names outside the
// static skip set; only searchable ones are streamed, but every name is
// tracked for retirement and unsearchable ones are always evicted (see
// schemaCatalog).
func parseSchemaDatasets(list []space.DatasetSchema, skip map[string]bool) (searchable []schemaDataset, unsearchable []string) {
	for _, ds := range list {
		// Module-served collections (editor, chat) have their own
		// chunkers; this one indexes records datasets only.
		if len(ds.Owners) != 1 || (ds.Module != "" && ds.Module != space.RecordsModule) || skip[ds.Name] || strings.Contains(ds.Name, ":") {
			continue
		}
		var doc struct {
			Search struct {
				Title string          `json:"title"`
				Text  json.RawMessage `json:"text"`
				Scope string          `json:"scope"`
			} `json:"x-search"`
			Properties map[string]struct {
				XFormat map[string]any `json:"x-format"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(ds.JSONSchema, &doc); err != nil {
			// Malformed schema doc — not indexed, evicted unconditionally.
			unsearchable = append(unsearchable, ds.Name)
			continue
		}
		var linkFields map[string]string
		for field, f := range doc.Properties {
			if mode := LinkMode(f.XFormat); mode != "" {
				if linkFields == nil {
					linkFields = map[string]string{}
				}
				linkFields[field] = mode
			}
		}
		sd := schemaDataset{name: ds.Name, typeId: ds.Owners[0], linkFields: linkFields, shared: ds.Shared}
		textFields, ok := parseSearchTextFields(doc.Search.Text)
		scope := doc.Search.Scope
		if scope == "" {
			scope = ScopeBasic
		}
		switch {
		case !ok, doc.Search.Title == "" && len(textFields) == 0, !ValidScope(scope):
			// Malformed text mapping, no search annotation, or a broken
			// scope override (which must not silently land in the
			// default scope — the resolveIndexedProp stance): no text
			// docs. Still streamed for its edges when a field carries
			// references; otherwise evicted unconditionally.
			if len(linkFields) == 0 {
				unsearchable = append(unsearchable, ds.Name)
				continue
			}
		default:
			sd.searchable = true
			sd.titleField = doc.Search.Title
			sd.textFields = textFields
			sd.scope = scope
		}
		searchable = append(searchable, sd)
	}
	return searchable, unsearchable
}

// parseSearchTextFields decodes the discovery doc's `x-search.text`
// wire forms: absent/empty-string → no text mapping, a bare string →
// one key, an array of strings → the keys in order. Anything else
// (wrong JSON type, non-string elements) reports !ok — the dataset is
// treated like a malformed doc. Empty keys inside a valid array cannot
// appear in a validated declaration and are dropped defensively.
func parseSearchTextFields(raw json.RawMessage) (fields []string, ok bool) {
	if len(raw) == 0 {
		return nil, true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if s == "" {
			return nil, true
		}
		return []string{s}, true
	}
	var keys []string
	if err := json.Unmarshal(raw, &keys); err != nil {
		return nil, false
	}
	for _, k := range keys {
		if k != "" {
			fields = append(fields, k)
		}
	}
	return fields, true
}

// trackRetired diffs the current runtime name set against everything
// seen for the space: vanished names accumulate as retired (definition
// removed), re-appearing names un-retire.
func (c *SchemaChunker) trackRetired(spaceId string, allNames []string) {
	current := make(map[string]bool, len(allNames))
	for _, name := range allNames {
		current[name] = true
	}
	c.mu.Lock()
	known := c.known[spaceId]
	if known == nil {
		known = map[string]bool{}
		c.known[spaceId] = known
	}
	for name := range known {
		if !current[name] {
			if c.retired[spaceId] == nil {
				c.retired[spaceId] = map[string]bool{}
			}
			c.retired[spaceId][name] = true
		}
	}
	for name := range current {
		known[name] = true
		delete(c.retired[spaceId], name)
	}
	c.mu.Unlock()
}

// EvictText implements TextEvictor: link-only datasets (link fields,
// no usable search mapping — a cleared `x-search` included) keep
// their edges but must lose their text docs every page, the stance
// `unsearchable` takes for datasets with nothing to keep.
func (c *SchemaChunker) EvictText(_ context.Context, sp space.Space, attached map[string]bool) []string {
	cat := c.resolve(sp)
	var out []string
	for _, ds := range cat.searchable {
		if !ds.searchable && attached[ds.typeId] {
			out = append(out, ds.name)
		}
	}
	return out
}

// EvictDatasets implements DynamicChunker: searchable catalog datasets
// whose owning type is not attached to this object, every unsearchable
// runtime name (x-search absent or cleared), and every retired name.
// The resolved catalog is stashed for the paired ChunksSince.
func (c *SchemaChunker) EvictDatasets(ctx context.Context, sp space.Space, attached map[string]bool) ([]string, error) {
	cat := c.resolve(sp)
	var out []string
	for _, ds := range cat.searchable {
		if !attached[ds.typeId] {
			out = append(out, ds.name)
		}
	}
	out = append(out, cat.unsearchable...)
	spaceId := sp.Id()
	c.mu.Lock()
	for name := range c.retired[spaceId] {
		out = append(out, name)
	}
	c.pending[spaceId] = cat
	c.mu.Unlock()
	return out, nil
}

// ChunksSince streams the object's runtime-dataset entries past the
// cursor: per active dataset (owning type attached), every record with
// ApplySeq > since maps x-search.title → Title and title + the joined
// text fields → Data.
// Tombstones and records whose mapped fields render empty yield removal
// entries (Data == ""). Datasets the worker just evicted (type not
// attached) are never streamed in the same page.
func (c *SchemaChunker) ChunksSince(ctx context.Context, sp space.Space, objectId string, since uint64, yield func(IndexEntry) error) error {
	// Consume the catalog the paired EvictDatasets resolved (one-shot);
	// an unpaired call resolves fresh.
	c.mu.Lock()
	cat := c.pending[sp.Id()]
	delete(c.pending, sp.Id())
	c.mu.Unlock()
	if cat == nil {
		cat = c.resolve(sp)
	}
	dss := cat.searchable
	if len(dss) == 0 {
		return nil
	}
	row, err := objectRow(ctx, sp, objectId)
	if err != nil {
		return err
	}
	if row == nil || IsDeleted(row) {
		return nil // structural eviction is the indexer's job
	}
	attached := Members(row)
	for _, ds := range dss {
		if !attached[ds.typeId] {
			continue // evicted by the worker via EvictDatasets
		}
		err := RecordsSince(ctx, sp.Query(objectId, ds.name), since, func(rec *anyenc.Value, seq uint64) error {
			recordId := string(rec.GetStringBytes("id"))
			if ds.shared {
				// An entry names its record inside the object, as an
				// any:// record link does.
				recordId = space.PlainRecordId(objectId, recordId)
			}
			e := IndexEntry{
				Scope:    ds.scope,
				ObjectId: objectId,
				Dataset:  ds.name,
				RecordId: recordId,
				ApplySeq: seq,
			}
			if !IsDeleted(rec) {
				if ds.searchable {
					title := renderSearchValue(fieldValue(rec, ds.titleField))
					text := renderTextFields(rec, ds.textFields)
					e.Title = title
					e.Data = joinTitleText(title, text)
				}
				for field, mode := range ds.linkFields {
					for _, l := range ValueLinks(sp.Id(), objectId, ds.name, e.RecordId, mode, fieldValue(rec, field)) {
						l.Field = field
						e.Links = append(e.Links, l)
					}
				}
			}
			return yield(e)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// objectRow reads the object's shared-collection row, tombstones
// included (nil when the row doesn't exist at all). One returns a
// copy: an iterator's Doc is valid only until Close.
func objectRow(ctx context.Context, sp space.Space, objectId string) (*anyenc.Value, error) {
	row, err := sp.QueryObjects().
		Filter(query.Key{Path: []string{"id"}, Filter: query.NewComp(query.CompOpEq, objectId)}).
		Projection(space.ProjectionOpts{IncludeDeleted: true}).
		One(ctx)
	if errors.Is(err, space.ErrNotFound) {
		return nil, nil
	}
	return row, err
}

// fieldValue resolves a mapped field on the record; an empty mapping
// resolves to nothing.
func fieldValue(rec *anyenc.Value, field string) *anyenc.Value {
	if field == "" {
		return nil
	}
	return rec.Get(field)
}

// renderSearchValue turns a mapped field value into indexable text by
// its ACTUAL type — the SDK does not validate x-search fields against
// declared kinds (dynamic datasets may map undeclared fields): strings
// as-is, numbers canonical, instants as RFC 3339 (a searchable
// "2026-08" prefix — stamped createTime/modifyTime fields are instants),
// arrays a newline join of those, anything else empty.
func renderSearchValue(v *anyenc.Value) string {
	if v == nil {
		return ""
	}
	switch v.Type() {
	case anyenc.TypeString:
		return string(v.GetStringBytes())
	case anyenc.TypeNumber:
		return renderNumber(v.GetFloat64())
	case anyenc.TypeDateTime:
		return renderDateTime(v)
	case anyenc.TypeArray:
		var parts []string
		for _, el := range v.GetArray() {
			switch el.Type() {
			case anyenc.TypeString:
				parts = append(parts, string(el.GetStringBytes()))
			case anyenc.TypeNumber:
				parts = append(parts, renderNumber(el.GetFloat64()))
			case anyenc.TypeDateTime:
				if text := renderDateTime(el); text != "" {
					parts = append(parts, text)
				}
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

// renderTextFields renders each mapped text field and joins the
// non-empty values with a blank line in mapping order — one body per
// record. A missing/empty field contributes nothing, same as an empty
// single-field `text`.
func renderTextFields(rec *anyenc.Value, fields []string) string {
	var parts []string
	for _, f := range fields {
		if v := renderSearchValue(fieldValue(rec, f)); v != "" {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, "\n\n")
}

// joinTitleText builds Data so Title's terms also appear in it (the
// IndexEntry contract — Title only adds ranking weight, and the content
// hash is over Data alone).
func joinTitleText(title, text string) string {
	switch {
	case title == "":
		return text
	case text == "":
		return title
	default:
		return title + "\n" + text
	}
}
