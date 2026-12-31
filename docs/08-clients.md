# Client recommendations

The call patterns that keep a client correct and cheap on top of the
contract in `03-api.md` (endpoints + bodies) and `04-events.md` (SSE
lifecycle). Read those for the wire shapes; read this for *how to use
them*.

## 1. Writes go through the module's handler methods

A module's storage collections are written **only** through their
bespoke handler endpoints — never through a generic write path:

- chat: `POST/PATCH/DELETE /v1/spaces/:s/objects/:o/chat/messages[/:msgId]`
  and `…/:msgId/reactions/:emoji`
- editor: `POST/PATCH/DELETE /v1/spaces/:s/objects/:o/editor/:collection/blocks[/:id]`
  — `:collection` is the storage collection: `editor_blocks` for the
  canonical body (an editor dataset with no key), or the namespaced
  `<typeId>_<key>` of an editor dataset under a key of its own

The endpoints build the ops the module's handler accepts — it stamps
server-owned fields (`creator` / `createdAt` / `modifiedAt`), enforces
author-only edit/delete and keys reactions per identity — and run the
write's side effects (a chat send notifies push). The write-shaped
exceptions are the `…/editor/:collection/markdown` routes, which are
render/import *transforms* over the editor storage collection, not
dataset writes. Pick by change shape:

- **Targeted change** ("tick this box", "fix this line") →
  `PATCH …/editor/:collection/markdown` with `{edits: [{oldText, newText}]}`.
  Never do `GET → string-replace → PUT`: the PATCH matches
  server-side against the current state, so it can't clobber
  concurrent edits and a stale quote fails loudly
  (`markdown.no_match` → re-`GET` and quote the exact text).
- **Full rewrite / import** → `PUT …/editor/:collection/markdown`.
  A save of a body you read sends that read's `version` as
  `ifVersion`; on `409 markdown.conflict` merge into
  `details.content` and retry with `ifVersion: details.version`.
  A version holds within one server run: when `startedAt` in
  `GET /v1/health` changes, re-read the document before saving
  (`03-api.md` § Versions and conflicts).
- **Tail growth** (logs, transcripts) → `POST …/editor/:collection/markdown/append`.

An editor that renders empty paragraphs must emit and parse blank
runs the way the markdown routes encode them — one blank line
separates two blocks, each further blank line is an empty paragraph,
and an edge run has no separator to build on. Serialize and parse
have to be exact inverses, or every load reshapes the document and
saves the difference back. Full rule in `03-api.md` § Empty
paragraphs.

Every write returns the shared `api.ModifyResult`
(`{versionId, changeId, recordIds}`), never the record body —
`recordIds[0]` is the server-derived id on a create, and `versionId` is
the change's version. Use `versionId` to keep your own writes consistent
with the live stream: stamp `_ver.<op.path> = versionId` on the records
you just wrote so that when the matching `/query/subscribe` event arrives
you recognise it as your own and don't double-apply (and so you can order
it against remote changes). Read the resulting record back through
`/query` — the write never returns it.

## 2. Preflight-validate writes against the object's owners

An object carries **one type** — `any.type`, what it IS — and **any
number of collections** — `any.collections`, what it is filed under.
Together they are the object's *owners*: the ids whose properties and
parts it holds. Set both at create time, or later through
`POST …/properties/:objectId/type/:typeId` and
`POST …/properties/:objectId/collections/:collectionId`:

```
POST /v1/spaces/:spaceId/objects
{ "type": "page", "collections": ["<collectionId>"],
  "initialProperties": { "any": { "name": "Notes" } } }
```

- **Don't call a dataset write endpoint unless the object's type
  declares the storage collection.** A storage collection —
  `chat_messages`, `editor_blocks`, a namespaced `<typeId>_<key>` —
  lives on an object only while its `any.type` has a part declaring it
  (`03-api.md` § Parts and modules); a write without it is `400
  dataset.not_declared`, and no write sets a type for you. Resolve the
  declaring types once per space from `GET /v1/spaces/:id/datasets`
  (the storage collection's `owners`), check the object's `any.type`
  (read its row from the per-space `objects` storage collection) before
  writing, or create the object with the type up front. Don't fire the
  write and hope. Collections declare no parts, so they never carry
  datasets. A document type is the built-in `page` (plain body, no
  properties) or any type with an editor part — for a type an app
  ships, the catalog's (`28-well-known-bundles.md`), so every client
  and device converges on one.

- **Preflight-validate property values against the owner's property
  definitions.** Property values live under `<ownerId>.<propId>`, and
  the owner is the object's type or one of its collections; values go to
  `POST …/properties/:objectId/set/:ownerId`, one owner's namespace per
  call, and a write under an owner the object does not have is refused.
  Fetch the definitions once per owner — the two routes have the same
  shape:

  ```
  GET /v1/spaces/:spaceId/types/:typeId/properties
  GET /v1/spaces/:spaceId/collections/:collectionId/properties
  ```

  Each entry is a `PropertyDef` (`kind`, `xFormat`, and for object
  kinds nested `items` / `properties` / `required`). The server refuses
  a bad write whole: a value of the wrong `kind` is `400
  property.kind_mismatch`, an undeclared property id `400
  property.not_found`, an owner the object does not carry `400
  dataset.not_declared`, and a value that does not fit the descriptor's
  current slug `400 property.format_violation` (`27-descriptors.md`).
  Check the same rules client-side so a form reports the problem
  before the round trip.

- **Render off the type; file with collections.** Layout and parts are
  the type's, and an object has exactly one — so a renderer reads
  `any.type`, resolves that type's `layout` and parts, and draws. There
  is no contest to resolve and no ranking to apply. Collections carry
  properties only: they add columns and they decide what an object shows
  up under, never how it looks. A picker offering "what is this?" lists
  types; a picker offering "where does this go?" lists collections, and
  both hide the entries flagged `hidden`.

- **Retyping and unfiling leave values behind.** Setting a new type, or
  detaching a collection, does not delete the old owner's namespace:
  its values stay on the row as orphan data, read-tolerant and
  writable again the moment the owner comes back. Render off the
  current owners, not off whatever namespaces the row happens to hold.
  `DELETE …/properties/:objectId/collections/:collectionId` pre-flights
  nothing, so it is also how you strip a collection id that should
  never have been on the row; a wrong type is repaired by setting the
  right one (there is no unset — every object has a type).

## 3. Reads go through query / subscribe

One read path per dataset: a snapshot via `POST /v1/spaces/:id/query`, or a
live stream via `POST /v1/spaces/:id/query/subscribe`. For a per-object
dataset pass `objectId` + `dataset` — the storage collection's name
(`chat_messages`, `editor_blocks`, a namespaced `<typeId>_<key>`; read
them off `GET /v1/spaces/:id/datasets` or the type's `…/parts`); the
cross-object firehose is `POST /v1/spaces/:id/objects/query[/subscribe]`.
Body shape (filter / sort / limit / offset / includeTotal / projection /
mailboxCapacity / driftBudgetPercent) is in `03-api.md`; SSE frame
lifecycle is in `04-events.md`.

- **Prefer `query` over `subscribe`.** Use the one-shot snapshot whenever you
  don't need live updates. It's cheaper, has no mailbox/drift lifecycle to
  manage, and can't close on overflow. Only open a `subscribe` stream when
  the client actually renders changes in realtime.

- **Always set `limit`, sized to what the view shows.** A list loads
  more by growing its window: the same read again at `offset: 0` with a
  larger `limit`. A one-shot read can page on a cursor. An unbounded read
  can produce a huge snapshot response or overflow a subscribe mailbox;
  treat it as a bug. Only a whole-object read has no `limit`: one
  document's `editor_blocks`, a history view at a version.

- **Page a one-shot read on an absolute cursor, not `offset`, for
  anything that mutates under you.** `offset` floats — row 50 becomes
  row 51 the moment a record lands ahead of it, so paging a live
  dataset by offset silently skips and repeats rows. A cursor filter on an indexed sort field doesn't float:
  the next page is `{ "<field>": { "$lt": <lastSeen> } }` (`$gt` on an
  ascending sort) with the same `sort`, and the index bounds the read.
  A row whose sort key changes mid-pass moves relative to the cursor,
  so the pass can miss it or return it twice.

  A field that can tie carries an `id` tiebreak in both `sort` and the
  filter, next to the first page's own filter. Without it, tied rows
  have no specified order and a page boundary inside a tie skips rows.
  - `id` takes the last key's direction: `-<field>` pairs with `-id` and
    `$lt`, an ascending field with `id` and `$gt`. A mismatched
    direction skips and repeats rows.
  - Ids compare as byte strings: a fixed order for the tiebreak, never a
    time order.
  - The cursor values are the last row's values exactly as it returned
    them. A `modifiedAt` cursor takes the `{"$date": …}` object; a bare
    number matches nothing.

  A sort with several keys pages on an `$or` with one arm per key
  (`09-query.md` § Paging); a list sorted on a multi-value property
  grows its window instead.

  `modifiedAt` ties often (whole seconds). Chat's field, `_ver.id`, ties
  too: the records one change creates share it, as when a batch of
  messages is written through `…/modify`. Across `objects` rows `_ver.id`
  repeats and orders nothing, so there the cursor is the declared sort
  field.

  ```json
  { "sort":   ["-modifiedAt", "-id"], "limit": 50,
    "filter": { "$and": [
      { "any.type": "<typeId>" },
      { "$or": [
        { "modifiedAt": { "$lt": { "$date": "<last.modifiedAt>" } } },
        { "modifiedAt": { "$date": "<last.modifiedAt>" }, "id": { "$lt": "<last.id>" } } ] } ] } }
  ```

  `offset` is fine only for a frozen, point-in-time snapshot you won't
  page across writes.

- `sort` is an array of field-path strings; a `-` prefix means descending.
  `filter` is mongo-style — operators include `$lt` / `$gt`. On `subscribe`,
  `sort` is required when `limit > 0`.

- **"Recently modified" lists sort on `modifiedAt`.** Every `objects` row
  carries the derived row-root stamps `author` / `createdAt` /
  `modifiedAt` / `modifiedBy` / `spaceId`; `{"sort": ["-modifiedAt", "-id"]}`
  is the recency ordering (`["-createdAt", "-id"]` for creation order).
  `modifiedAt` bumps on any synced write to the object and converges
  across peers, but it's the author's wall clock — fine for sorting and
  display, never a sync fence.
  It holds whole seconds and resolves last-writer-wins by version, not by
  clock: the winning change can carry an earlier timestamp, so
  `modifiedAt` can move backwards.

- **"Modified by X" comes from the same change as `modifiedAt`.** Render the
  two together — the pair always names one change, never one change's time
  beside another's signer (`03-api.md` § Data plane for the convergence
  rules). `modifiedBy` is an account identity in the encoding used by
  `author`, chat `creator`, `identity` in `GET /v1/spaces/:spaceId/members`
  and `id` from `GET /v1/account`: resolve name and icon through the members
  list, and through `GET /v1/identities/:identity` for a past writer who has
  since left the space. Sort and page on `modifiedAt` (indexed); filtering on
  `modifiedBy` scans. A row without it is one not yet rebuilt, or a change
  whose signer is unknown — not "nobody modified it".

- **Timestamps are instants, not numbers.** Every server-stamped time —
  the row-root stamps, chat `createdAt` / `modifiedAt`, runtime-dataset
  stamps — and every `datetime`-kind property (the `date` / `datetime`
  slugs) reads back as `{"$date": "2026-08-05T17:00:00.000Z"}`. Unwrap
  the one key (`new Date(v.$date)`), and use the same shape in filter
  literals and writes: `{"modifiedAt": {"$gte": {"$date": "…"}}}`. A bare
  string or number does not error — ordering comparisons are bracketed
  by type, so a bare literal never compares against an instant and a
  range filter that forgets the wrapper comes back empty.

- **Ordinary lists exclude the bin.** An object moved to the bin is
  filed under the built-in `bin` collection (`03-api.md` § Collections);
  every list, tree and picker adds
  `{"any.collections": {"$nin": ["bin", "template"]}}` to its filter, and the bin
  view is `{"any.collections": "bin"}` sorted `["-bin.movedAt", "-id"]`,
  rendering `bin.movedBy` through the members list like `modifiedBy`. Move and
  restore are the plain `POST` / `DELETE
  …/properties/:objectId/collections/bin` calls — the server stamps and
  clears the two properties in the same change — and permanent deletion
  stays `DELETE …/objects/:id`. The object keeps its type throughout, so
  it restores as what it was. `/search` does not know about the bin: a
  binned object's text still surfaces as a hit, and a hit carries no
  membership, so drop binned hits by reading the hit's object row (or its
  `any.collections` from a cached list) before rendering. The clause's
  second id is the built-in `template` collection: a template is an
  object of its target type filed under it (`31-templates.md`).

- **Aggregate server-side instead of reducing client-side.** Counts per
  group, top-N rollups, tag distributions: don't page the whole dataset
  over HTTP — POST a pipeline to the sibling `…/aggregate` endpoints
  (same two scopes, snapshot-only). Put `$match` first so it runs on an
  index, and mind the deliberate MongoDB divergences (group key comes
  back as `id`; compute operators are a closed set). Date operators work
  on stored instants — `$dateTrunc` by month is a real group key. See
  `14-aggregation.md`.

## 4. Chat: newest-first reads and backward pagination

**Where `<chatObjectId>` comes from:** any object whose type declares
a chat part is a chat. The space's general chat is the catalog's
`general-chat` usecase — `POST /v1/catalog/general-chat/setup
{"spaceId": …}` — and `<chatObjectId>` is the `rootId` of its
`system:general-chat/v1` bundle in the reply. The call is
adopt-or-install, so every client lands on one object, and the root is
derived — its id is a function of the space and the bundle id,
computed offline, identical on every device and member, so the chat
cannot fork even when two sides install while apart (the 1-1 case,
where neither participant is the owner). Full guidance: `16-chat.md`
§ Finding the chat object for a space, `03-api.md` § Chat.

Chat sorts `["-_ver.id", "-id"]` (descending) **uniformly** — initial view,
live tail and history paging all sort the same way; `-id` breaks the tie
between messages one change created. `_ver.id` is the record's
`VersionId` at creation — its position in the any-sync DAG (the SDK's
lex-monotonic, per-change DAG order). Sorting by it orders messages by
**logical DAG order**, not wall-clock time. It's stamped once at creation
and never bumped by edits, so that order is stable across message edits.
Once you set a `limit` (rule above), descending is the *only* correct
direction — see the live-tail reasoning below.

**Open a chat view** — just subscribe. Don't `query` first and then
subscribe: the subscribe stream's `snapshot` frame *is* your initial
newest-N load (the windowed engine emits it atomically with registration —
see `04-events.md` § Contract that clients must respect). A separate up-front `query`
refetches the same rows and opens a gap/dup race against the first
`changes` frame. Use a one-shot `query` (below) only when you *don't* want
live updates.

```
POST /v1/spaces/:spaceId/query/subscribe
{ "objectId": "<chatObjectId>",
  "dataset":  "chat_messages",
  "sort":     ["-_ver.id", "-id"],
  "limit":    50 }
```

The `snapshot` frame carries the newest 50; apply it, then apply each
`changes` frame (new messages in `added`, edits in `updated`, deletes /
reaction-offs in `removed`).

**Read without subscribing** — when you only need a point-in-time render
(no live updates), the one-shot query is the same window:

```
POST /v1/spaces/:spaceId/query
{ "objectId": "<chatObjectId>",
  "dataset":  "chat_messages",
  "sort":     ["-_ver.id", "-id"],
  "limit":    50 }
```

**Page into history** — scrolling up past the window. Take the oldest
message you currently hold (the last row of the sort: lowest `_ver.id`,
then lowest `id`) and `query` older messages (the subscribe window only
tracks the newest `limit`; older history lives behind a paged query, not
the stream). The cursor carries the `id` tiebreak (§ 3):

```
{ "objectId": "<chatObjectId>",
  "dataset":  "chat_messages",
  "sort":     ["-_ver.id", "-id"],
  "filter":   { "$or": [
    { "_ver.id": { "$lt": "<oldest._ver.id>" } },
    { "_ver.id": "<oldest._ver.id>", "id": { "$lt": "<oldest.id>" } } ] },
  "limit":    50 }
```

Repeat until a short or empty page. Reverse each page client-side if you
render oldest-at-top.

**Why descending, not ascending:** the `limit`-sized window holds the top of
the sort. With `-_ver.id` that's the newest messages, so new arrivals enter
the window (and the oldest drops out as `removed`). Ascending would pin the
*oldest* `limit` and new messages would never appear.

## 5. Live subscriptions: hold a window, recover by resubscribing

A `subscribe` stream is a moving window over the dataset, not a feed you
accumulate. Treat it as one and the lifecycle stays simple.

- **Hold a window, not a database.** The `any-store` instance inside the
  server *is* the store. Keep the current window in memory and apply the
  stream's `added` / `updated` / `removed` deltas to it — no client-side DB,
  no mirror, no second copy to pour rows into and reconcile. A parallel store
  is overhead that re-implements what the subscription already gives you, and
  it's the thing that drifts out of sync with the wire.

- **Recover from a `closed` stream by resubscribing, not reconciling.** Every
  `closed` reason is terminal; all but `object_deleted` (the object is gone,
  drop the view) mean "open a fresh POST" (see `04-events.md`
  § Contract that clients must respect). For the two load-shedding reasons, the reopened
  snapshot *already* reflects current state — rebuilding it from a giant delta
  is the expensive path the engine is deliberately refusing:
  - `drifted` — the engine could not keep the window equal to storage. A
    window at `offset: 0` re-reads storage when rows leave it, so it loses
    rows only while those re-reads fail, and a window that holds every
    match counts nothing; a window past an offset counts every held row
    that is deleted or stops matching. Either closes once the losses reach
    `driftBudgetPercent` of `limit` (default 30 — 15 rows of a 50-row
    window), and at once when a row cannot be read or the window cannot
    be re-read after a rebuild of its rows.
  - `overflow` — events arrived faster than the client drained the SSE mailbox
    (`mailboxCapacity`, default 256, min 16) — e.g. a cold reconnect against a
    busy dataset.

  Both thresholds are request-tunable when a workload needs more headroom.
  The drift budget is **ignored when `limit == 0`**.

  What a re-read found arrives in a `changes` event with an empty
  `versionId` and no `ops`: apply it like any other, taking each `doc`
  whole.

- **Window size costs memory on both sides.** The server keeps a copy of
  every row a windowed subscription holds for as long as the stream is
  open, and the client holds the same rows. Size the window for what the
  UI shows.

- **Cross-check client state against the DB when debugging.** `any-store-cli`
  reads the same local DB that backs `any-store`. Sort a storage collection by
  `-_ver.id`, mutate a record, re-query, and watch the new value land with its
  own version — the same CRDT-with-versions shape the change arrives in over
  the wire. Client in-memory state should layer versions the way the DB does,
  so the DB is the reference when reconciling a divergence.

## 6. Search: hybrid by default, read `vectorStatus` before trusting recall

`POST /v1/spaces/:spaceId/search` searches the server's local index
(BM25 full-text + semantic vectors over chats, editor blocks, and
object properties — pipeline in `13-index.md`, wire shape in
`03-api.md` § POST /v1/spaces/:spaceId/search).

```json
POST /v1/spaces/:spaceId/search
{ "query": "what did we decide about the reranker?",
  "scopes": ["chat", "agent"],     // optional scope slugs (open set)
  "limit": 10,                     // records; default 10, max 100
  "mode": "hybrid" }               // default; or "fts" / "vector" / "title"
```

Call patterns:

- **Default to `hybrid`.** It fuses lexical and semantic ranking
  (reciprocal rank) and degrades to FTS by itself when the embedder
  can't help. Only pin `mode: "fts"` for exact-term lookups (ids,
  names, error strings) or `mode: "vector"` when paraphrase recall
  matters more than precision.
- **Titles come first by themselves.** Every `hybrid` / `fts` reply
  opens with the objects whose name matches the typed words — `match`
  on the hit says how: `exact`, `prefix` (starts with), `phrase` (in
  order inside), `words` (all present) — then the content hits. The
  last word is treated as unfinished unless the query ends in a space,
  so `mario ka` lists Mario Kart, Mario Kart 64, Super Mario Kart before
  any page that mentions them. Render a `match` hit as the object; a
  hit without `match` is a record of its object.
- **A search box types against `mode: "title"`.** It is the title
  block alone — no embedding, no content legs, one hit per object — and
  the default call on pause or submit, with the same `limit`,
  `require`, `exclude` and `filter` and no `scopes` that leave out
  `basic`, opens with the same block followed by content, so the two
  lists line up. Send the typed string as it is: the title block
  treats the last word as unfinished unless a space follows it, and
  typed quotes, stars and carets are text to it while the content legs
  read them as operators (`03-api.md` § search). A client that also
  wants content hits for an unfinished word appends `*` to the last
  word of the pause call when the string does not end in a space; a
  partial that spells a stop word (`in`) loses that star to stop-word
  stripping. `require` / `exclude` bind a title hit against the name
  alone, so a term that lives in bodies empties the title block.
- **Check `vectorStatus` in every reply** before drawing conclusions
  from an empty/weak result set: `used` means semantic recall
  participated; `unavailable` means the embedder is configured but
  down, still loading its model, or slower than the server's query
  budget (`index.search.queryEmbedTimeout`, default 5 s) — results are
  lexical-only *right now*, retry may differ — or its model answers at
  a dimension the index does not hold, until the index is rebuilt;
  `disabled` means this server never runs vector search — don't
  retry, adjust your query style to lexical; `skipped` is the echo of
  your own `mode: "fts"` / `"title"`, or the title block filled the
  page.
- **Hits carry identity, not full records.** `{scope, objectId,
  dataset, recordId, chunk?, data, dataOffset?, dataTotal, score,
  match?}` —
  `data` is a ≤ `maxData`-rune window (default 512) of the indexed
  text around the first matching term; `dataOffset` / `dataTotal`
  locate it in the chunk's full text, and `maxData: -1` asks for the
  whole chunk. Long records index as several chunks; the hit is the
  record's best-ranked one (`chunk` says which), one hit per record,
  and `limit` counts records — no client-side dedupe. Ask for
  `passages: N` (max 10) to get the record's next best matching chunks
  on `hit.passages`, same window fields. To hydrate the full record,
  query the dataset: `POST /query` with `dataset = chat_messages /
  editor_blocks` filtered by `id == recordId`. For `dataset == "prop"`
  hits (property values), `recordId` is the propId — or the reserved
  `name` / `description` for the built-ins — and the value lives on
  the object: `GET /properties/:objectId`.
- **Scopes are an open set** of slugs: `basic` (blocks, object
  names/descriptions), `chat`, `props` (user property values,
  default-on, FTS-only, `"<prop name>: <value>"` entry text), and
  whatever scopes a property's `meta.index` or a runtime dataset's
  `search.scope` names (e.g. `agent`, `meetings`). An
  unknown-but-valid scope returns no hits; a malformed one is `400
  search.bad_scope`. A content-only search passes `scopes` without
  `props`.
- **Threshold only a hybrid content score.** A reply with
  `scoreScale: "unit"` scores its content hits 0–1, comparable across
  responses: 1 is first on every fused leg. BM25 (fts, and the title
  block whatever the mode) and cosine compare only within one block of
  one response — rank those, don't threshold. A hybrid search that
  degraded to fts carries no `scoreScale`.
- **Freshness model**: new writes are FTS-searchable within ~the
  debounce (250ms); the vector leg lags by one embed round. The index
  is local: a new or rebuilt index backfills every record the server
  holds, and until the backfill finishes `/query` is the exhaustive
  read.
- **Narrow by object with `filter`, never by post-filtering hits.**
  `filter` takes the `/objects/query` grammar over the hit's host
  object row and binds every hit in every mode, with `limit` counting
  matching records — so "outside the bin and the templates" is
  `{"any.collections": {"$nin": ["bin", "template"]}}`, "within this
  type" is `{"any.type": "<typeId>"}`, "this
  month" is a `modifiedAt` range, and a combination is one `$and`.
  Dropping hits client-side returns short or empty pages whenever most
  hits fall outside the filter. Read `truncated` on the reply: when set,
  the server's read budget ended before `limit` matching records were
  found — narrow the query or the filter rather than paging further.
- Errors: `409 index.disabled` (indexer off on this server), `400
  index.no_embedder` (`mode: "vector"` on an FTS-only server), `503
  index.embedder_unavailable` (`mode: "vector"` while the embedder is
  down, loading, or over the query budget — retryable — or answers at
  another dimension than the index, until it is rebuilt), `400
  filter.invalid` / `filter.unknown_operator` (a bad `filter`), `400
  request.invalid_field` (`scopes` or `passages` with `mode: "title"`),
  `503 index.not_ready` (the space's full-text index is being
  rewritten in place after an update, or not created yet — retry, and
  show `index.fts_upgrade.<spaceId>` from the process view meanwhile).

## 7. Direct (1-1) chats: derive by identity, approve incoming

A 1-1 (direct) space is shared by exactly two identities and derived from
both account keys — both peers compute the *same* spaceId, so there is no
invite token to pass. The peer's identity is the `id` from their
`GET /v1/account`, exchanged out-of-band (QR, link, a shared space's
member list). Full contract: `03-api.md` § One-to-one (direct) spaces.

**Open / reach out** — POST the peer's identity; the space is active
immediately (implicit self-approval). Idempotent — calling it again (or
after a decline) returns the same space:

```json
POST /v1/spaces/one-to-one
{ "otherIdentity": "<peer account id>" }     // → 201 SpaceInfo (status "active")
```

The reply's `spaceType` is `"any.onetoone"` — that is how you tell a
direct chat from a regular space in any list (the on-wire `type` matches,
but classify on `spaceType`). Its chat is the general chat, set up by
both sides (below).

**Discover incoming requests** — when someone reaches out to you, a
*pending* row appears (surfaced automatically by the server's inbox
notifier, or seeded by your app via `register-incoming` below). It is not
materialized or synced until you accept. Read pending requests off the
space list — they're hidden from the active-only default, so filter
explicitly:

```
GET /v1/spaces?status=one_to_one_pending        // snapshot
POST /v1/spaces/query/subscribe                  // live
{ "dataset": "spaces",
  "filter": { "spaceType": "any.onetoone", "remoteStatus": null },
  "sort": ["-createdAt", "-id"], "limit": 50 }
```

On each change, re-read the snapshot: a row's status resolves from
several fields, which `?status=one_to_one_pending` applies for you.

The pending row carries the peer's display hint (`name` / `iconCid`) for
rendering "Alice wants to chat" without syncing anything.

**Accept / decline** by the pending row's `id` (the server reads the peer
identity off the row — you don't re-derive it):

```
POST /v1/spaces/:spaceId/one-to-one/accept      // → 200 SpaceInfo (status "active"), materializes + syncs
POST /v1/spaces/:spaceId/one-to-one/decline     // → 204; synced sticky, suppressed on all your devices
```

Decline is account-wide and never auto-resurfaces; a later explicit
`POST /v1/spaces/one-to-one` with that identity un-declines and activates.

**Out-of-band discovery** — if your app learns of an incoming request
through its own channel (no coordinator inbox), seed the pending row
yourself; it's idempotent and never materializes storage:

```json
POST /v1/spaces/one-to-one/register-incoming
{ "peerIdentity": "<peer account id>",
  "displayHint": { "name": "Alice", "iconCid": "..." } }   // → 204
```

**Names.** The participants exchange their profile keys inside the
space, so once the 1-1 is active on both sides each can decrypt the
other's profile — the acceptor's included, which no other channel
delivers to the initiator. The name lands with the SDK's background
identityRepo fetch. Render the peer id-only until
`GET /v1/identities/:identity` (or the members list) carries a `name` —
the same rule as for every contact (§ 8). The pending row's `displayHint`
covers the time before that. Never read the key rows themselves; every
read route refuses them.

Once a 1-1 is active, everything else is identical to a regular space —
both members are writers, so create objects, send chat
(`dataset=chat_messages`), and subscribe exactly as in §1–5. Read the two
participants through the normal members list. Deleting a 1-1 is
local-only and re-derivable: `DELETE /v1/spaces/:spaceId` offloads it, and
a later `POST /v1/spaces/one-to-one` brings it back.

The 1-1's chat is the same general chat as everywhere else: both
participants run `POST /v1/catalog/general-chat/setup {"spaceId": …}`
(§ 4) — the initiator right after creating the space, the acceptor
after accept — and land on the one derived root on the first attempt;
neither side is refused while the other is unsynced (`16-chat.md`
§ Finding the chat object for a space).

## 8. Members-with-roles vs. the identities directory

Two surfaces resolve "who is this person," and they answer different
questions — don't conflate them.

- **A space's roster, with rights** → `GET /v1/spaces/:id/members`. Each
  row carries the member's `permission`
  (`owner`/`admin`/`writer`/`reader`/`guest`) **and** their profile (`name` /
  `iconCid`) **and** `status` — everything a "Members" panel with avatars
  and roles needs, in one call. This is the authoritative source for
  roles. Subscribe to `…/members/subscribe` for live role/membership
  changes.

- **A display name/icon for any account id you hold** (a chat message's
  `creator`, a 1-1 peer, a mention, a `member` value) → `GET /v1/identities[/:identity]`,
  the account-global directory. Cache it once and resolve ids across
  every space. Subscribe to `/v1/identities/subscribe` to keep the cache
  fresh as profiles resolve.

```
GET /v1/spaces/:id/members        # roster + roles for ONE space
GET /v1/identities                # global id → profile, all spaces
GET /v1/identities/:identity      # one contact (404 if never seen)
```

The directory carries **no rights** — it has no permission field. To
show "Alice is an admin of space X," read space X's members list;
iterate `IdentityInfo.spaceIds` if you need her role in each shared
space. There is no cross-space role rollup.

**Tolerate empty names.** Profiles are encrypted and decryptable only by
contacts who received the key through a shared space's ACL or a 1-1
invite. A freshly-seen contact — or any contact on a freshly-restored
device, before background resolution completes — surfaces **id-only**
(empty `name`). Render a fallback (truncated id, generated avatar) and
let the `updated` subscribe frame fill it in. Never block UI on a
resolved name; the directory is the only resolution surface.

**Avatars.** A directory row's `iconCid` is the content address of the
account's avatar; the image itself comes from
`GET /v1/identities/:identity/icon` (own avatar:
`GET /v1/account/icon`). Cache the bytes keyed on `iconCid` and refetch
when an `updated` frame changes it. A `404` means no avatar yet (render
the fallback); a `409 file.not_available` means the bytes are not
fetchable right now — a stale reference while the owner is replacing
the avatar, or a network with no public read base — keep the fallback
and retry later. The own avatar is set with `PUT /v1/account/icon`
(raw raster-image body, 1 MiB cap); `PUT /v1/account/metadata` carries
name and description only.

## 9. Files: attach fire-and-forget, download as plain HTTP

The full model is `17-files.md`; the call pattern for a client that
attaches and renders files:

**Attach and move on.** Upload with the raw-body POST and treat the
201 as done — registration is durable in the CRDT immediately:

```
POST /v1/spaces/:id/objects/:objId/files?name=photo.jpg
Content-Type: image/jpeg
<raw bytes>
→ 201 {fileId, size, inline, durable:true|false, cached:true, …}
```

Know what attach latency includes: local work only. Attach never waits
on the network — it registers the file, queues the backup and returns
`durable: false` (`true` only for inline files and content already
backed up in the space); a persistent queue uploads in the background.
Treat the 201 as done and don't block the UI on `durable`. For a
"not backed up" badge, hold `GET …/files/stats` and refresh it on
`GET …/files/subscribe` events (state `inflight`/`limited`/`plan_required` →
`durable`). `limited` means the network refused for quota on the charged
storage pool — the space owner's pool on non-1-1 spaces, or each
uploader's own pool on 1-1 spaces — offer a retry
(`POST …/files/:fileId/retry`) once the charged pool has room again
(`GET /v1/account/limits` reads this account's pool). `plan_required`
means file backup waits for a sync plan and resumes automatically once
the account holds one.

**Receiving a file another member sent.** There is no push
notification channel to build — the file IS space data. Subscribe to
the object's payload rows
(`POST …/objects/:objId/files/query/subscribe`): the sender's file
shows up as an `added` row, and — the part that matters — the moment
it becomes fetchable shows up as an **update on the same row when
`networkSign` lands** (the broker's custody receipt is a synced
cleartext row field; the row usually arrives unsigned, since the
sender's backup runs after its attach returns). Then GET
`…/files/:fileId/content`. Downloading before that point returns
`409 file.not_available` — a retry-later state, not an error to
surface. Two things that do NOT signal remote availability: the
per-space `GET …/files/subscribe` status stream (deliberately local
transitions only) and polling in a tight loop (just wait for the row
update). Names/mime for rendering come from `GET …/files/:fileId`
(the payload rows carry only the cleartext fields).

**Render by URL, not by API call.** The content endpoint is a regular
HTTP resource with correct mime, filename, and Range support — point
media elements straight at it and let the browser stream/seek:

```html
<img   src="http://127.0.0.1:2046/v1/spaces/SP/files/F1/content">
<video src="http://127.0.0.1:2046/v1/spaces/SP/files/F2/content" controls>
```

A media element cannot send a header. On a server that requires tokens the
host of a managed server signs the URL, avatars included
(`32-local-auth.md` § File links); a client of a standalone one requests the
content itself with its token.

Reference a file from a record as its `fileId` (plus whatever denorm
you want for instant rendering — size, mime, name are stable). For
thumbnails, attach the rendered image as a variant
(`?variant=thumb&variantOf=<fileId>`) and request
`…/content?variant=thumb`.

**File lists are per object:** `GET …/files?objectId=` (typed, with
names) or live from `POST …/objects/:objId/files/query/subscribe`
(cleartext rows — read names with `GET …/files/:fileId` for the rows
shown). The query path
404s (`file.not_found`) until the object's first attach — treat that
as an empty list, not an error.

**Deleting.** `DELETE …/files/:fileId` removes the file for every
member and cascades to its variants; a live files/query window sees
the row as a `removed`. It is not idempotent — an already-deleted id
404s, which a UI retry should treat as success. Local bytes are
reclaimed by cache GC, not synchronously (`17-files.md` § Delete).

## 10. Live-surface budget: subscribe to views, not data

The single most expensive thing a client can do is hold a wide live
surface. Each subscription costs the server a held window, a mailbox,
and event-build work on every write to the watched scope — and costs
the client a stream to drain and recover. History size is nearly free
(reads are indexed); *breadth of live surface* is what scales badly.
Budget it by principle:

- **State is queryable; subscriptions only tell you it changed.**
  Anything worth rendering or reacting to is materialized into rows
  and row properties (unread flags and counters are the worked
  example). Never keep a subscription open in order to *know*
  something — query for it on demand; subscribe only to *learn of
  changes* to what is currently rendered.

- **The live surface scales with what's on screen, not with how much
  data exists.** One subscription per open view: the visible list
  (one space-wide objects query), the open document or chat (one
  per-object subscription). NEVER one subscription per object of a
  list — "subscribe to all chats/documents to watch them" is
  the canonical anti-pattern; a thousand objects must not mean a
  thousand streams. Closing a view closes its subscription.

- **Aggregates ride rows so that one list subscription covers them.**
  When you are tempted to fan out subscriptions to compute something
  across objects (unread totals, activity badges), the answer is a
  materialized property on the object row plus the list subscription
  you already hold. If the aggregate you need is not materialized,
  ask for it to be — do not fan out around the gap.

- **Durable consumers use cursors, not event streams.** Anything that
  must not miss changes (an indexer, a notifier, an exporter) keeps
  its own cursor / high-water marks — in its own storage when it has
  to pick up where it stopped across a restart — treats live
  events purely as a wake-up signal, and catches up by pulling
  since-cursor or diffing against a snapshot. Events may drop by
  design (overflow, drift, restarts); the recovery contract is always
  "re-pull / resubscribe", never "the stream is complete".

- **Recover from state, not from history.** After a disconnect, a lost
  cursor, or a generation change, rebuild from a snapshot of current
  rows — never by replaying the missed event gap. Snapshots are one
  indexed query; gap replay is unbounded.

Worked example of all five at once: desktop notifications across every
chat in every space — one objects subscription per space watching
counter properties, the space's unread feed for what to toast, point
queries for toast bodies, snapshot-as-badges on boot. Its feed cursor
stays in memory: a notifier does not replay what arrived while it was
closed. See `16-chat.md` § Desktop notifications.

## 11. Mobile push: cache the space keys, decrypt without the server

A push notification arrives when `any` is probably NOT running — the
OS hands it to your notification extension (iOS NSE / Android
messaging service), and there is no server process to ask. Everything
you need to render it must already be cached natively.

Every space row carries the material as `SpaceInfo.push`
(`{spaceKey, encKey, encKeyId}`; omitted while the SDK hasn't derived
it yet — e.g. a join still pending):

```
GET /v1/spaces                        → upsert push of every row
POST /v1/spaces/query/subscribe       → rotations arrive as row updates
```

The receiver loop is three rules:

1. **Append-only key cache per space** — `{encKeyId → encKey}` in the
   OS keystore, readable from the notification process (iOS: shared
   access group, available after first unlock; Android:
   Keystore-wrapped prefs). Never delete old keys: late payloads carry
   the pre-rotation `keyId`.
2. **Refresh while alive** — upsert on every app foreground from
   `GET /v1/spaces`; hold the space-list subscribe stream while the
   app is open so a read-key rotation lands before the next push
   encrypted under it.
3. **On push**: look up the message's `keyId` → cache miss ⇒ show a
   generic "New message" and move on; hit ⇒ AES-256-GCM decrypt
   (12-byte nonce prefixed to the ciphertext, no AAD) and render from
   the payload JSON (`spaceId` / `chatId` / `senderName` / `agentName` /
   `text` are all in the plaintext).

Full contract — payload shape, key derivations, heart compatibility,
the security bound on a leaked `encKey` — in `20-push.md`
(§ Receiver-side keys).

## 12. Account-level data: bundles on the tech space

Anything private to the account, synced across its devices and spanning
spaces, is a bundle on the **tech space** (`techSpaceId` from
`GET /v1/account`). The startup contract:

1. **Read, don't ensure.** `GET /v1/spaces/<tech>/bundles` answers from
   the account's own registry: an account is open only once its tech
   space was created on this device or has synced (§ 14), so an absent
   bundle is not installed as far as this device has synced. Adopt by
   taking `rootId` off the row; subscribe to the raw `bundles` dataset
   for live updates.
2. **Ensure on first write.** `POST …/bundles` with `{"id": "<app>/v1",
   "hidden": true, "parts": [...]}` — a CREATED root minted by the
   server. The root declares a type, and a declaring root hosts its own
   records, so the parts' records live on it with no flag and no
   self-membership; `hidden` keeps it out of pickers, and it is
   deletable (uninstall = `DELETE …/bundles/<id>`). Idempotent: the first
   call installs, later calls adopt. Use a created root: the registry
   already converges installs, so `"derived": true` buys nothing but
   permanence. Derive only when a fork would be UNMERGEABLE (chat-like
   content — the server's own general chat is the canonical case), and
   accept the price: permanent, uninstallable.
3. **On a fork** (two devices installed while apart): the registry
   converges on one winner, the other lands in `losers`. Merge the
   loser's records into the winner through your own schema, then
   `POST …/bundles/:id/resolve` with the loser root id.

A bundle's records datasets are namespaced to its root: `favorites/v1`
declares an `entries` part and reads and writes the storage collection
`<rootId>_entries` (read the name off the parts list — guide:
`25-favorites.md`), so two bundles never collide on a key. Tree edge
cases — an entry whose folder is removed, a
move that forms a cycle across devices — are read-side product rules:
compute the same view from the same records everywhere, never repair
with writes.

## 13. Saved views: ensure the defaults, patch by path, one window per visible group

A client both *writes* saved views (`24-data-views.md`) as shared
configuration and *reads* them back on every render, so the call
patterns matter more than the record shape.

- **Ensure one dataview object per host, and address it, not the
  host.** A dataview is its own object — `type: "dataview"`, with the
  property `dataview.host` naming what its views are over: an ordinary
  object, a type or a collection. Find it with a plain objects query,
  `{"any.type": "dataview", "dataview.host": "<hostId>"}` sorted
  `["id"]`, and create it
  only when that comes back empty:

  ```
  POST /v1/spaces/:spaceId/objects
  { "type": "dataview",
    "initialProperties": { "dataview": { "host": "<hostId>" } } }
  ```

  Create when the user first saves a view, not when the object opens —
  it is a DAG write. Every read and write below takes the dataview
  object's id as `objectId`; the host is only a property value. Two
  devices creating while apart leave two dataview objects for one host:
  pick the winner deterministically everywhere (lowest id), merge the
  other's records into it, and delete the loser.

- **Ensure the default dataview and its default view, never
  create-on-open.** Two levels: a `dataviews` record (`default`,
  `{name, pos}`) and a `views` record (`default`, `{dataview:
  "default", name, layout, pos}`), each upserted under a fixed id so two
  devices opening the same object converge on one table with one view
  instead of minting two. **Then read `rejections`.** A deleted id is
  burned forever, and re-upserting it returns `200` with a rejection and
  creates nothing — a client that checks only the status code renders an
  empty view list with no error. On a rejection, fall through to the
  next id in a deterministic sequence (`default-2`, `default-3`, …);
  walking the same sequence everywhere is what keeps devices converging
  on the same replacement. View ids are one namespace per host, so a
  second dataview's views take `<dataviewId>.<key>` ids
  (`board.default`) and walk their own sequence.

- **Never offer to delete the last view — and delete a dataview's
  views yourself.** "At least one dataview with one view always exists"
  cannot be enforced server-side — the delete gate is per-record, not
  per-dataset — so it is your rule; it also protects users from
  burning the well-known ids. Deleting a dataview does not cascade: its
  views stay as orphans (`{"filter": {"dataview": "<id>"}}` still finds
  them), so delete them in the same batch, or re-parent them with one
  `$set dataview`.

- **Patch by path; a root `$set` merges, it does not replace.**
  `{"type": "$set", "path": "layoutSettings.order", "value": [...]}`
  touches one path and bumps `modifiedAt`; a root `$set` of the whole
  record merges its keys and leaves `creator`, `createdAt` and your
  `localSettings` intact. Per-path writes still concurrent-merge better:
  two members retuning different parts of a view both keep their edit.

- **Autosave: debounce the synced half, and put churn in the local
  half.** Dragging a column boundary emits a write per frame if you let
  it. Column widths belong in `localSettings` (`"scope": "local"` —
  explicit record id, no upsert, no DAG change, invisible to other
  members); genuine shared intent — renames, filter changes, column
  visibility and order — goes to the synced fields, debounced. Render
  the merge of `layoutSettings` and `localSettings`, local winning per
  key.

- **One subscription per list, not one per view.** The dataview list is
  a `…/query/subscribe` window on `dataset: "dataviews"` sorted
  `["pos", "id"]`; the active dataview's view list is a second window on
  `dataset: "views"` with `{"filter": {"dataview": "<id>"}}`, sorted
  `["pos", "id"]` (indexed) — §10's budget applies unchanged. The
  *contents* of the active view are a third window; inactive dataviews
  and views cost nothing.

- **Save the query keyed by `propId`, and scope it by type.** `xKey`
  paths never reach the server, so a saved view keyed by xKey resolves
  for nobody; propIds also survive a property rename. And a saved filter
  must carry `{"any.type": "<typeId>"}` (or `{"any.collections":
  "<collectionId>"}` for a filing scope) — `objects` holds every object
  in the space and the negation operators match field-absent rows, so an
  unscoped "status is not done" returns type definitions and bundle
  roots along with the rows you wanted.

- **Grouping is preflight-then-fan-out, one window per VISIBLE group.**
  There is no grouped query. On opening a view with a `groupBy`, run a
  preflight `/objects/aggregate` for the property's distinct values with
  counts; that answer decides whether the field is groupable at all (more
  distinct values than your column budget — a few dozen, well under
  `groupLimit` — or a `400 aggregate.limit_exceeded` means no, fall back
  to the ungrouped list without dropping the `groupBy`). Take columns
  from the property's option catalog in its `pos` order so empty options
  still get a column and columns don't reshuffle by count, then read each
  group through its own plain windowed query. Collapsed and off-screen
  groups get no window.

  `/aggregate` is snapshot-only, so nothing about grouping updates
  itself. Split it: the **column set streams** — subscribe to the
  `properties` dataset on the property's owner — the type or collection
  that declares it — and a new or renamed option arrives live, no
  polling — while **counts and dangling keys** need the
  preflight re-run on a coalesced timer (tens of seconds) while the view
  is *visible*, plus immediately whenever the filter, the `groupBy` or
  the catalog changes. Stop the timer when the view is hidden.

  Two shapes bite here. A **multiselect** needs `$unwind` before
  `$group`, or you group by the whole array and get one column per
  distinct *combination*; counts then legitimately sum to more than the
  object count. And the **"no value" group** arrives as `id: null` for a
  single-value property but is *absent* for a multiselect (`$unwind`
  drops docs missing the field), so count it separately with
  `{"$exists": false}` — type-scoped, since that operator matches
  everything without the field.

- **Reconcile broken rules client-side.** `query` and `layoutSettings`
  are opaque to the server precisely so a rule naming a deleted property
  fails *soft*: you keep the view editable and mark the rule invalid,
  rather than the server rejecting the write. Options are
  dangling-tolerant the same way — a value can reference an option key
  that no longer exists in the catalog.

- **Timestamps are instants.** `createdAt` / `modifiedAt` read as
  `{"$date": "<RFC 3339>"}`; a numeric decode target silently yields
  zero, and a filter literal needs the same shape.

## 14. Auth: read the capability bits, hold the credential, log in every launch

The server's ownership mode (`02-server.md` § Modes) decides what an
auth UI may offer. These rules are normative for every client:

1. **Read `GET /v1/auth` before rendering any auth affordance.** Show
   sign-out, account switching, quit and pairing only where the matching
   `capabilities` bit is true. Never infer a capability from the `mode`
   string.
2. **On a managed server the client owns the account list.** The server
   cannot enumerate keys it never stored; `accounts` is empty. Build the
   picker from your keystore.
3. **Store the account credential (`mnemonic` or 32-byte `accountKey`).**
   Show a generated recovery phrase once at creation so the user can back
   it up; paired devices hold only the 32-byte `accountKey` seed. Neither
   carries a device identity — the server caches `device.key` per account,
   so replaying the stored credential on every launch keeps the same
   `peerId`.
4. **Delete the stored credential on sign-out**, or the account is not
   actually signed out on that device. A keystore wrapper without a
   delete is incomplete.
5. **Never write key material to a log, breadcrumb or crash report.**
6. **Treat `200 {alreadyAuthorized: true}` as success**, not an error
   path. On a **mnemonic** or **`accountKey`** request it confirms the
   credential belongs to the running account (standalone also verifies
   `wallet.key` and upgrades a seed-only wallet on a matching `mnemonic`;
   see `33-pairing.md`).
7. **Pass `replace: true` only on a deliberate user-initiated switch.**
   It invalidates every subscription held against the old account
   (`closed{reason: deauthorized}`).
8. **Handle `401 auth.required` at the transport layer**, not only at
   boot. A managed server can return to unauthorized mid-session; route
   back to the auth gate.
9. **Create with `{}`, log in with `mnemonic` or `accountKey`, and show the wait.**
   Creating an account works with no network and opens at once.
   Logging in to an existing account on a device that holds nothing of
   it does not open until the account has synced once: the reply and
   `GET /v1/auth` carry `login`, `authorized` stays false, and guarded
   routes but `DELETE /v1/account/deletion` and
   `POST /v1/account/access-code` answer `503 auth.login_pending`. Show
   a "waiting for sync" screen driven by `login.sync` and the peer
   counts — `offline` means nothing to sync from is connected, while
   `plan_required` completes on its own when the account's space list
   already exists on a sync node, or when absent on sync nodes waits in
   `plan_required` until a direct P2P peer syncs it, an access code is
   redeemed (`POST /v1/account/access-code`, opening with whatever
   spaces the network/account holds), or `DELETE /v1/auth/login`
   cancels — follow
   `GET /v1/auth?wait=<revision>` (`03-api.md` § Auth) until
   `authorized`, and offer a cancel: `DELETE /v1/auth/login`, called
   while `login` is reported, discards the login and what it made on
   the device, so forget the account after it. Start nothing that works
   on the account before then. The wait can outlast the app: a login
   cut off before its first sync waits again on the next launch, so the
   same screen is where a launch lands when `GET /v1/auth` reports
   `login`.
10. **Re-read the bound address after any lifecycle transition.** A
    `:0` server gets a different port on respawn, and an embedded
    server's `SetDeviceState` may rebind to a new port when the old one
    was taken (§ 19).
11. **Send a token when the server requires one**: `GET /v1/health` then
    says `tokensRequired: true` (`32-local-auth.md`). A managed host sends
    its control token on the owner's operations, sign-in included, and on
    every other call an app token, which it creates with
    `POST /v1/tokens`. A standalone client sends the server's own token,
    from its file, on both. Neither the control token nor the server's own
    token goes to a page or to another program: those get an app token,
    and a tool that is not yours gets a key, limited to the spaces the
    user chose (`POST /v1/keys`). Such a tool can ask for its key, and the
    client that holds the owner's credential shows the request to the user
    (`32-local-auth.md` § Asking for a key).
    `401 token.invalid` is no sign-out: the host creates a new app token,
    without sending the old one along, a standalone client reads the file
    again, and a program that was given its token tells its host. While no
    account is open an unknown token answers `401 auth.required` instead,
    the sign-in call too: drop an old token before you sign in.
12. **A second engine for the same account on one device needs its own
    root.** Device identity is cached per `(root, account)`; sharing a
    root means sharing a datastore.
13. **One data root per network.** An account's data is pinned to the
    any-sync network that wrote it; `409 auth.network_mismatch` means
    the root was pointed at another network. A host that can target
    several networks (staging and production builds) gives each its own
    root.

Managed hosts, per launch: spawn `run --mode managed --addr
127.0.0.1:0`, read `LISTENING` and `CONTROL_TOKEN` from stdout (or pass
`embedded.Options.Mode` + `ControlToken` in-process), `POST /v1/auth
{mnemonic}` with the control token (`POST /v1/tokens` too when tokens are
required), and stop with `POST /v1/shutdown` + the control token.

## 15. Links panel: backlinks, forward links, refresh on the bus event

The contextual panel of an object, a block or a record is three reads
over the link index (`03-api.md` § Links and backlinks, pipeline in
`13-index.md` § Links):

```
GET /v1/spaces/:s/objects/:o/backlinks                       what links here
GET /v1/spaces/:s/objects/:o/backlinks?record=<b>&dataset=editor_blocks   what links this block
GET /v1/spaces/:s/objects/:o/links                           what this links to
```

Call patterns:

- **Render `object` and `parts` as two groups.** `object` is what
  points at the entity itself; `parts` what points at one of its
  blocks, messages or values. A block link is a block link — never
  count it as a second link to the page.
- **Show the kind.** `mention`, `link`, `card`, `embed`, `relation`;
  the set is open, so render an unknown kind as a plain reference.
- **Navigate by the source place.** `source.dataset` +
  `source.recordId` locate the block or message; `prop` + the property
  id, with `source.typeId`, locate a value. Build the deep link with
  `anyuri.BuildRecord` / the object form — never guess from the target.
- **Refresh on `links.updated`.** Subscribe to the device bus
  (`GET /v1/events/subscribe?scope=device&type=links.updated`) and
  re-read when `data.targets` names the entity's object key
  (`any://o/<sp>/<obj>`), or its own key for an identity or file —
  match on `targets`, never on the event's `spaceId`, which names the
  space the writing records live in. The
  index lags a write by the indexer's debounce, so read the panel on
  open and on the event, never assume the write is visible in the
  same tick.
- **Across spaces**, `GET /v1/backlinks?target=any://o/<sp>/<obj>`
  answers from every space this device indexes; a space absent from
  the reply has no edge to show. Names come from one
  `objects/query` with `id $in` per space.
- **Write links so the index sees them.** Object references in text
  are markdown links with `any://` destinations; a whole-line
  `[Name](any://o/…)` paragraph is a card; property references go
  into a `relation` property as bare `any://<objectId>` values — the
  only form a relation accepts, so a relation never points across
  spaces or at a block; a text link does. Member references go into a
  `member` property as `any://u/<identity>` values. A runtime dataset
  field that carries references under any other slug declares
  `xFormat.links` (`27-descriptors.md`), or the index never reads it;
  `relation`, `member` and `markdown` imply the marker, and
  `xFormat.links: "none"` keeps a field out of backlinks on purpose.
- **Identity targets are account-global.** `any://u/<identity>` is the
  same key in every space, so "everywhere I am mentioned or assigned"
  is one `GET /v1/backlinks?target=any://u/<myIdentity>`; `kind` tells
  a `mention` in text from a `relation` written by a `member` value.
  Reply pings are not edges — they live in the chat message's
  `mentions` field (`16-chat.md` § Mentions).
- **Above 500 backlinks the reply is a cut, not a page.** `truncated`
  says so; the order is the index's own (source object, dataset,
  record), not recency, and there is no continuation — a popular
  object shows an arbitrary 500. Narrow with `?kind=` or a part.

## 16. Shared datasets: records of many objects, one read

A dataset whose records are read across objects — a series kept per
day object, line items kept per order — is declared `shared`
(`03-api.md` § Shared datasets). Each record still belongs to the
object it is written on.

```
POST /v1/spaces/:s/types/:t/parts            declare: {"key":"series","datasets":[{…,"shared":true,"indexes":[…]}]}
POST /v1/spaces/:s/upsert                    write one object's records: {objectId, dataset, records}
POST /v1/spaces/:s/query                     one object:    {objectId, dataset, …}
POST /v1/spaces/:s/datasets/query            every object:  {dataset, …}
POST /v1/spaces/:s/datasets/query/subscribe  the same, live
```

Call patterns:

- **Declare it shared from the start.** The flag is pinned; a dataset
  that already exists keeps its storage.
- **Key records by what orders them.** With `idRule: user`, a
  fixed-width sortable id (`2026-01-05T14`) makes one object's time
  range a range of `id` with no index — filter `id` from
  `<objectId>/2026-01-05T00` up to `<objectId>/2026-01-06T00`, the
  form a read returns — and makes a re-import through `upsert`
  idempotent.
- **Store a dense series in chunks.** One record per hour holding an
  array of samples, not one record per sample: every record carries
  its own version map and keys.
- **Declare the index the cross-object read needs.** A filter or sort
  on a field across all objects scans unless an index leads with that
  field — `{"key":"by_start","fields":["start"]}` for a range on
  `start`. Declare it with the dataset, while it is empty: an index
  added later is built over every record, and all writes on the
  device wait for that build (`dataset.index.<spaceId>` in the process
  view).
- **One known object: the per-object scope.** `…/query` with
  `objectId` reads that object's range of the collection. The dataset
  scope is for a read that spans objects.
- **Match records by `id`.** A read returns
  `id: "<objectId>/<recordId>"`; `modify` returns the same form in
  `recordIds`. Pass either form back on a write to the same object.
  For an `any://` link, the `recordId` segment is the part after the
  `/`.
- **Bound a live stream.** Subscribe to the dataset scope with a
  `limit` and a sort that ends in `id`, next to the `filter`. An
  unbounded stream holds every record of the dataset.
- **Retention is deleting objects.** Deleting an object removes its
  records; a live stream sees them leave as `removed`.

## 17. Child spaces: read the row, govern by the child's id

A child space is a full space created under a parent: its own members,
its own read key. Membership in the parent gives no access to it; the
parent's owner and admins govern it, and read it only as members of it.
The parent is an **organization**: a space of type `any.organization`,
created as one, and otherwise a space like any other. Full contract:
`03-api.md` § Child spaces.

**Create** the organization with its type, and a child with the
parent's id. Offer the child when the row's `type` is
`any.organization` and its `SpaceInfo.ownRole` is `writer`, `admin` or
`owner`. The call is local: it answers `403
space.parent_permission_denied` and creates nothing when the row shows
`reader`, and does not judge a row whose role reads `none`, as on a
device that has not loaded the parent.

```json
POST /v1/spaces
{ "name": "Acme", "spaceType": "any.organization" }    // → 201 SpaceInfo, type any.organization

POST /v1/spaces
{ "name": "Design", "parentSpaceId": "<parent id>" }   // → 201 SpaceInfo, type any.organization.space, parentSpaceId set
```

A space of another type never becomes an organization, and
`409 space.parent_invalid` answers a parent that is not one. Tell an
organization and a child by `type`, not by `spaceType`, which on a
derived space is a tag its application chooses. A space list filtered
on `type: "any.space"` shows neither organizations nor their children:
name the three types in the filter,
`{"type": {"$in": ["any.space", "any.organization", "any.organization.space"]}}`.
The operator of a network switches organizations on with a
child-spaces limit above zero, and only once its nodes do not accept
protocol 13, the protocol a release that does not know the two types
speaks: a device on such a release then syncs nothing through the
network's nodes.

Such a device still syncs directly with another device of its account,
over the local network or p2p. With rows it gets that way, or got while
the nodes still accepted it, it lists and opens organizations and their
children as ordinary spaces and creates neither. It keeps neither
`parentSpaceId` nor `refusal` of the rows it receives (an update of
that device alone does not bring them back: `parentSpaceId` returns
when the space is next opened on an updated device, `refusal` at the
coordinator's next answer about that child, which a push from a device
that holds it gets), and it can delete an organization with no answer
from the coordinator (**Delete**, below). Every device of an account
runs a release that knows organizations before the account uses them.

**List** from two sides. A member reads the children it belongs to off
its own space list, live, by `parentSpaceId`:

```json
POST /v1/spaces/query/subscribe
{ "filter": { "parentSpaceId": "<parent id>" }, "sort": ["-createdAt", "-id"], "limit": 100 }
```

An admin or the owner of the parent reads every child, the ones they
are no member of included, from the coordinator:
`GET /v1/spaces/:parentId/children` → `{children: [{id, status}]}`,
`status` being `active` or `deletion_pending`.
That call needs the network and stores nothing, so read it when the
screen opens, not on a timer. For a parent created a moment ago it
answers `409 space.not_pushed`, then `409 space.parent_not_available`,
until the parent is on the network: show no children and read again.
A refused child has no children, and the list answers the code of its
refusal for it until the refusal clears.

**A refused child.** The network accepts a child when it is first
pushed. Until then, and after a refusal, it is a working local space
that no node holds: its content is on this device alone. Read `refusal`
off the row (it is synced to every device of the account) and offer:

| `refusal` | Offer |
|-----------|-------|
| `parent_permission_denied` | Ask an admin of the parent for the writer role, then retry. |
| `child_limit_reached` | Tell the owner of the parent: the limit is theirs (`GET /v1/account/limits` → `childSpaces` on their account). Retry once they have room. |
| `space_limit_reached` | Tell the user: the limit is their own account's, the number of spaces the network lets one account hold. No route reads it. Retry once the account holds fewer spaces; the server also asks again by itself. |
| `parent_not_available` | The parent is not on the network yet. Wait: the server asks again by itself. Retry to ask at once. |
| `parent_deleted` | The parent is deleted, or its deletion is under way. Delete the child, keep it as a local space, or retry once the owner of the parent has taken the deletion back: the deletion of that owner's account holds the parent in deletion for a period and can be reverted. The server does not ask again by itself. |
| `parent_invalid` | Final. Delete the child or keep it as a local space. |

Retry with `POST /v1/spaces/:spaceId/retry-push`: `204` means accepted,
and the row's `refusal` clears; a refusal answers the code of the
failed check (`409 acl.limit_reached` for `space_limit_reached`), and
the row holds the same answer. The server also asks
again by itself, except after `parent_invalid` and `parent_deleted`, so
the button is for "the cause is gone, ask now", not a requirement.
After `parent_deleted` it is the only way back: a child refused while
the deletion of its parent was pending stays refused after that
deletion is taken back, until a retry.
`503 network.unreachable` changed nothing, and neither did
`409 account.plan_required`, `409 account.deletion_pending` or
`409 account.deleted`: without a sync plan, or when the account is
deleted or its deletion is pending, the coordinator accepts no space of
it. On `account.deletion_pending` offer the revert of the
deletion, not another retry. `account.deleted` also covers a pending
deletion this device has not read yet, which it does every five
minutes: `deletion` on `GET /v1/account` then says which. A refused
child is on no node, so sharing it (invite, direct add) answers the
refusal's code at once: clear the refusal first. A device of the
account that does not store the child asks the nodes for it before it
answers that code, and with no node in reach it answers only when the
request ends.

**Members.** Only a member of the parent becomes a member of a child. A
direct add of an outsider, an accept of a joiner who left the parent
and the join request of an outsider answer `409 acl.not_parent_member`:
the account joins the parent first. The same calls answer
`409 space.parent_not_available` while the parent's ACL is not on the
network yet, which passes by itself, and `409 space.parent_deleted`
when the parent is deleted or in deletion.

An organization and its children have no guest role: on a space whose
`type` is `any.organization` or `any.organization.space` the guest key
routes, and a direct add, a permission change and an accept at `guest`,
answer `409 acl.no_guest_role`. Offer neither the guest key nor the
`guest` permission there, and give read-only access with the `reader`
role.

**Govern from the parent** by the child's id, under `/v1/children`. The
caller need not be a member of the child; each call needs the network.

```
GET    /v1/children/:childId/members                                   // {members: [{identity, permission, status}], rotationPending}
POST   /v1/children/:childId/acl/remove     { "identities": [...] }    // admin or owner of the parent, nobody else
POST   /v1/children/:childId/acl/ownership  { "newOwner": "...", "oldOwnerPerm": "writer" }   // owner of the parent, or the child's own owner
DELETE /v1/children/:childId                                           // owner of the parent, or the child's own owner; for every member
```

Offer the removal to the parent's admins and owner, and the hand-over
and the delete to the parent's owner. The network also takes those two
from the child's own owner, whatever its role in the parent. The new
owner is a member of the parent (`409 acl.not_parent_member`
otherwise), and an admin of the parent does not remove an account that
is an admin or the owner of the parent
(`403 space.parent_permission_denied`).

The members read has no names: the caller holds no key of the child.
Resolve them through the parent's roster or the identities directory
(§ 8), and render an identity alone when neither knows it. Take the
identities to remove and the new owner (an `active` member) from this
read. The two ACL routes fail when the child's ACL changes while they
run, and are safe to repeat.

The read does not tell a member who accepted the direct-add invite from
one who declined it: both are `active`, and the hand-over to either
goes through. An owner that has not accepted holds the child on no
device until it accepts the invite. The read answers for any space the
account does not hold, a top-level one included: whoever knows the id
of a space reads the identities and roles of its accounts.

A removal from the parent side does not change the read key. The child
shows `rotationPending: true` on `GET /v1/spaces/:childId/members` to
its members until a device of an admin or the owner of the child
changes the key. Such a device does it by itself once it holds the
child: when its server starts, and while it runs. Show the state to the
child's admins; no call ends it. The parent side reads the same
flag on `GET /v1/children/:childId/members`: read it again after a
removal to see whether the child rotated. A child that stays pending
has no key-holder left to change the key, and deleting the child is the
only lever. The network accepts a change of the removed member that
names an ACL record from before the removal, and the child's members
read it; that member's own device stops writing once its copy of the
ACL shows the removal.

**Delete.** `DELETE /v1/spaces/:spaceId` on a child removes the
account's own copy, and deletes the child on the network only for its
owner. `DELETE /v1/children/:childId` is the delete for everyone, by
the parent's owner or the child's own owner.

A parent is deleted after its children, and a deleted child counts
until the coordinator has finished deleting it. Delete the children,
delete the parent once the list is empty, and remove each child the
delete then names:

```
GET    /v1/spaces/:parentId/children     // DELETE /v1/children/:childId each "active" one
GET    /v1/spaces/:parentId/children     // later, until {"children": []}
DELETE /v1/spaces/:parentId              // 204: done
                                         // 409 space.has_children with details.childSpaceId:
                                         //   DELETE /v1/spaces/:childSpaceId, then the parent again
                                         // 409 space.has_children without it: read the list again
                                         // 503 network.unreachable: nothing written here; call again
```

A child in deletion stays in the list as `deletion_pending` and leaves
it when its deletion is final. Until then the parent's delete answers
`409 space.has_children` and changes nothing: wait for the empty list
instead of retrying the delete.

The list is the coordinator's, and a child that no node holds is not in
it: one the coordinator refused, or one not pushed yet. Such a child is
in the account's own space list alone, and it blocks the delete as
well: the parent's delete answers `409 space.has_children` with its id
in `details.childSpaceId`. Remove it with
`DELETE /v1/spaces/:spaceId`, the delete of a space of the account's
own list, and delete the parent again; the answer names the next one,
if there is one. `409 space.has_children` with no
`details.childSpaceId` is the coordinator's: a child is left on the
network, so read the list again.

The delete of a parent the account owns, or whose owner this device
does not know, needs the network. On `503 network.unreachable` nothing
is written on this device, and the deletion can be pending on the
network: the coordinator may have taken it and its answer was lost.
Keep the parent on screen as it is and make the call again: `204` says
the delete is done, by this call or the one before, and another `503`
that the coordinator still gave no answer. A deleted parent
whose row reads `refusal: "has_children"` was deleted with no answer
from the coordinator about its children, in one of three ways: by a
device on a release that does not know the two types; on this release
while its row had no type yet and showed no role; or while a deletion
of the account itself was pending and was then taken back. It waits
for its children too, and the server sends its delete again by itself.
While a delete waits, the parent is an active space on the network:
only an account that is a writer or above in it and holds it as an
active space creates children under it, and each new child is one more
to delete first.

## 18. Sharing a space: repeat the same call, after the time the reply gives

Invite create (`POST …/invites`), the guest key (`POST …/guest-key`)
and a direct add (`POST …/acl/add`) need the space on the network. Two
of their answers mean "not yet", not "refused". Full contract:
`03-api.md` § Invites.

| Reply | Cause | The client |
|-------|-------|------------|
| `409 space.not_pushed`, header `Retry-After: 30` | the coordinator does not know the space yet: its first push has not landed within the call's 20 seconds | waits the seconds of `Retry-After`, then repeats the same call with the same body |
| `503 network.unreachable`, no `Retry-After` | no coordinator or node could be reached | keeps the action, and repeats the same call when the device is online again |

**`409 space.not_pushed`.** Nothing is shared and nothing is wrong: the
space is the account's own, and the server pushes it again every 30
seconds, the time the header carries. Show "the space is still reaching
the network", not an error. Take the wait from the header: a webview
origin reads it through CORS, and the Go client (`internal/client`)
carries it as `ServerError.RetryAfter`. Repeat the call that was made.
The three share this one condition, so another of them in its place
answers the same code.

**`503 network.unreachable`.** The reply has no time to wait for: the
network is out of reach, at once or after the call's 20 seconds. Do not
loop on it. Repeat the call when the device is online again: on the
user's next try, or once the space's `sync-status` shows a sync node
connected (`networkPeers` above zero).

**A repeat is safe.** A repeated guest key answers the same token. A
repeated mint that answers `409 invite.duplicate` means the invite is
there: read it on `GET …/invites`, and revoke it and mint again when
its row carries no `inviteToken`. Before a repeated direct add, read
`GET …/members` and add only the accounts it does not show: a batch
that names a member answers `409 acl.already_member`, and nobody of it
is added. That answer comes before any network request, so it is not a
reason to wait: drop the members from the batch and send the rest.

**A call the client gave up on can still be running.** Past the wait
for the first push the call goes on on the server for up to one minute,
whatever becomes of the request: a logout or a shutdown does not cancel
it, and its reply can then be lost. After a client timeout, a lost
connection or a reply that never came, read the result as above before
repeating the call.
`503 server.unavailable` from one of the three means the same: the
record may stand, without its token or its notifications.

A child the coordinator refused answers neither code: the mint and the
add answer the code of its refusal at once (§ 17), and waiting does not
clear it.

## 19. Mobile lifecycle: send both states, gate wake requests, track `listenerGeneration`

Mobile apps embedding the server (`any.xcframework` on iOS, `any.aar`
on Android) keep the engine running across locks and background phases
by reporting lifecycle transitions through `SetDeviceState(state)`
(`0` background, `1` foreground) instead of stopping and restarting the
engine.

- **Send both states, off the main thread.** Report `background` (`0`)
  when the app leaves the screen and `foreground` (`1`) when it
  returns. On a background wake (such as a silent push), send
  `background` (`0`) again before making HTTP requests so a dead
  listener is replaced and stale SDK connections are flushed. A state
  sent before `Start` (or between `Stop` and `Start`) answers code `8`
  and is remembered for the next `Start`. Call `SetDeviceState` off the
  main thread (as with `Stop`): it normally finishes in milliseconds,
  but in rare cases (such as another process taking the old port) the
  check can take about a second.
- **Hold a background task on iOS.** After sending `background` (`0`)
  on iOS, keep a `beginBackgroundTask` alive for about 5 s so the SDK's
  3 s grace period and P2P pause complete before iOS suspends the
  process.
- **Wait for the answer before the first request on wake.** On return
  to foreground (or on a silent push wake), hold outgoing HTTP requests
  until `SetDeviceState` returns. That guarantees requests hit the live
  loopback address after any listener replacement and run on a flushed
  SDK connection pool. A request sent before can reach another program
  that has taken the port, and gives it your token.
- **Reopen streams when `listenerGeneration` or `address` changes.**
  Record `address` and `listenerGeneration` from `Start` (`1`
  initially) and compare them against each `SetDeviceState` result.
  When either value changes, update the base URL, cancel open SSE
  streams, reset idle HTTP connections, and resubscribe; when neither
  changes, keep existing streams open. File links need a new `address`
  too, and keep their signature (`32-local-auth.md` § File links).
- **Restart only on failure.** Code `8` (not running) means the server
  must be started. Code `9` (listen failed) leaves the engine running
  without a listener: retry `SetDeviceState`, then stop and start if
  binding still fails.

## 20. Device pairing and seed-based login (`accountKey`)

Client contract for relay-only device pairing (protocol and HTTP details in
`33-pairing.md`, relay enablement in `30-global-p2p.md`):

- **Gate the UI on `GET /v1/auth` → `capabilities.pair`.** When `false`,
  pairing is disabled (`409 pair.disabled`; see `30-global-p2p.md`).
- **Keep pairing in the foreground.** Ephemeral pairing tunnels pause or drop
  when a mobile OS suspends the process; instruct the user to keep the
  pairing screen open and not to close or background the app until pairing
  finishes.
- **Treat the `ANYPAIR1` token as a secret.** It carries the ephemeral tunnel
  authentication secret; never log it or pass it in URLs or process arguments.
- **Gate holder approval behind OS device unlock.** Label `peer.name` /
  `peer.os` / `peer.version` as self-reported before calling
  `POST /v1/devices/pair/:id/confirm`, wrap self-reported `peer.name` and
  `offer.accountName` in Unicode bidi isolation (`U+2068`…`U+2069`) when
  rendering them alongside UI text, and subscribe to SSE before acting (SSE
  frames omit `payload` and `code`; read them from start / `confirm` or `GET`
  while active).
- **Managed hosts persist `accountKey` immediately on `/claim`.** In
  `granted`, call `POST /v1/auth/pair/:id/claim` once, persist the 32-byte
  base64 `accountKey` (which grants full account control) in the host
  keystore **before** calling `POST /v1/auth {"accountKey": …, "replace": …}`
  so a boot failure or interruption never loses the claimed seed. Use
  `POST /v1/auth/derive` to migrate a stored phrase to a seed.
- **Grants are irreversible once `keySent` is true.** The transferred 32-byte
  `accountKey` gives the joining device full control of the account. If the
  holder ends in any non-completed state after `keySent` turns `true`
  (`pair.grant_unconfirmed`, disconnect, cancel, or shutdown), warn the user
  that the joining device may still boot the account. Treat `peerId` in
  completed snapshots as peer-reported until the device registry syncs.

## See also

- `03-api.md` — endpoint catalog and request/response bodies.
- `04-events.md` — SSE frame lifecycle, `closed` reasons, capacity tuning.
- `06-errors.md` — error envelope and code namespace
  (`dataset.validation`, `property.kind_mismatch`, …).
- `13-index.md` — the search index: chunker contract, indexer pipeline,
  `/search` semantics.
- `14-aggregation.md` — aggregation pipelines: stage set, examples,
  limits, MongoDB divergences.
- `16-chat.md` — chat client guide: read tracking, the viewport rule,
  unread divider, client-side desktop notifications.
- `17-files.md` — files v2: tiers, durability states, cache/offload,
  variants.
- `20-push.md` — push notifications: sender model, payload wire shape,
  receiver-side key cache.
- `24-data-views.md` — saved views: record shape, what stays opaque,
  scope tiers, the grouping recipe in full.
- `33-pairing.md` — relay-only device pairing: PAKE sessions, seed-backed
  wallets, `/v1/auth/derive`, HTTP/SSE and CLI flows.
