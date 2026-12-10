---
title: How indexing works
description: Chunkers turn dataset records into index documents; the indexer consumes the change feed, evicts what disappears, and never blocks a write.
order: 40
---
# How indexing works

The index is a consumer of each space's change feed, not part of the write path. A set of chunkers describe how each dataset becomes index documents; a per-space worker pulls changed objects through them into a local database and keeps a cursor so it only ever does incremental work.

## Documents and ids

Every index document is `{id, scope, objectId, dataset, recordId, chunk?, data, title, hash, applySeq, vector?, pending?}` in a storage collection per space, and its id is

```
<objectId>:<dataset>:<recordId>            a record's first chunk
<objectId>:<dataset>:<recordId>␟<n>        chunk n of a long record (␟ = U+001F)
```

That shape is what makes removal cheap: deleting an object is a prefix delete on `objectId:`, retyping it is a prefix delete on `objectId:<dataset>:` for every storage collection the old type owned, and deleting one record is a range delete over its chunks. The database lives at `<account-dir>/index/index.db` and is entirely derived state.

## Chunkers, scopes, gating

| Source | Dataset in hits | Gate | Scope | Document |
|---|---|---|---|---|
| chat | `chat_messages` | the object's type owns the storage collection | `chat` | one message, `text` only (no author, reactions, attachments) |
| editor | each editor storage collection — `editor_blocks` or `<typeId>_<key>` | per storage collection: the object's type owns it | `basic` | a **window** of consecutive blocks (~1.5 KB, broken before each heading; a run of headings leads the text below it), `recordId = win_<firstBlockId>` |
| object name / description | `prop` | — | `basic` | raw value; `recordId` = `name` / `description` |
| user property values | `prop` | — | `props` (default) | `"<prop name>: <value>"`; `recordId` = the propId |
| runtime datasets | the dataset's storage collection | per dataset: the object's type declares it | `basic` (default) | title line + text fields from the declared `x-search` mapping |

- **Gating.** Module and runtime storage collections are indexed only while the object's type owns them — the `owners` a storage collection lists in `GET …/datasets` — or while the object is the definition root that declares that owner and hosts its own records, as the general chat does. Retype the object away from the owner and its documents for that storage collection are evicted.
- **Editor windows.** One document per block would give ~100-character chunks that embed badly and skew BM25 length normalization; windows avoid both. Because a window spans several records, the editor chunker rebuilds the object's full window set per editor storage collection and the indexer diffs it against stored content hashes — only new or changed windows are re-embedded, and an edit in a part's own editor never touches the canonical body's documents.
- **Property values** index by default. A property definition's `meta.index` is a three-state override: absent means scope `props`, `"<scope>"` routes it there (and into the vector pipeline), `"none"` excludes it — the opt-out for blobs and noisy enums. String, array (newline-joined) and number values index; booleans, null and objects never do. Type and collection definition rows are skipped wholesale.
- **Runtime datasets** are indexed only when their declaration carries an `x-search` mapping (`{title, text, scope}`, see [Runtime datasets](../database/runtime-datasets.html)); `text` may be one field or a list. An invalid scope slug makes the dataset unsearchable rather than silently landing in the default. A [shared dataset](../database/runtime-datasets.html#shared-datasets)'s entry carries the plain record id — the record's `id` without its `<objectId>/` prefix — so a hit and a link source name a record the way an `any://` record link does.
- **Never indexed:** runtime datasets declared without `x-search` (a program's source, for one), and file bytes.

Scopes are an open set of slugs; `basic`, `chat` and `props` are the vocabulary, and property or dataset overrides can mint more.

## The advance loop

<svg class="figure" viewBox="0 0 760 144" role="img" aria-label="Changes().Subscribe marks dirty, waits for the 250 ms debounce, then runs advance to page ChangedSince(cursor, 256), evict or chunk each object, commit one write transaction per page, and persist the local cursor.">
<style>
.fig10 .box{fill:var(--bg1);stroke:var(--line2);stroke-width:1}
.fig10 .mod{fill:var(--bg1);stroke:var(--accent);stroke-width:1}
.fig10 .t{font:600 13px var(--sans);fill:var(--fg);text-anchor:middle}
.fig10 .e{font:400 11px var(--mono);fill:var(--fg3);text-anchor:middle}
.fig10 .a{stroke:var(--fg3);stroke-width:1;fill:none}
.fig10 .h{fill:var(--fg3)}
</style>
<g class="fig10">
<defs><marker id="fig10-arrow" viewBox="0 0 8 8" refX="7" refY="4" markerWidth="8" markerHeight="8" orient="auto"><path class="h" d="M0 0 L8 4 L0 8 z"/></marker></defs>
<rect class="box" x="8" y="42" width="160" height="58" rx="8"/>
<text class="t" x="88" y="66">Changes().Subscribe</text><text class="e" x="88" y="85">space change feed</text>
<path class="a" d="M168 71 H194" marker-end="url(#fig10-arrow)"/>
<rect class="box" x="196" y="42" width="102" height="58" rx="8"/>
<text class="t" x="247" y="66">dirty</text><text class="e" x="247" y="85">mark space</text>
<path class="a" d="M298 71 H324" marker-end="url(#fig10-arrow)"/>
<rect class="box" x="326" y="42" width="128" height="58" rx="8"/>
<text class="t" x="390" y="66">debounce</text><text class="e" x="390" y="85">250 ms</text>
<path class="a" d="M454 71 H480" marker-end="url(#fig10-arrow)"/>
<rect class="mod" x="482" y="12" width="270" height="118" rx="8"/>
<text class="t" x="617" y="34">advance</text>
<text class="e" x="617" y="58">page ChangedSince(cursor, 256)</text>
<text class="e" x="617" y="77">per object: evict or chunk</text>
<text class="e" x="617" y="96">one write tx per page</text>
<text class="e" x="617" y="115">persist local cursor</text>
</g>
</svg>

Per dirty object the worker reads the shared objects row once, then: a deleted object → prefix delete `objectId:`; a storage collection the object's type does not own → prefix delete `objectId:<dataset>:`; otherwise stream the chunker's entries past the cursor — an entry with empty `data` deletes the record's documents, any other is split into chunk documents of at most ~2000 runes (chunk 0 keeps the record's id, later chunks carry a suffix and re-prefix the title) and upserted where its content hash changed, with chunks the record no longer produces deleted. All of a page's deletes and upserts land in one transaction, then the cursor moves. Re-applying a page is idempotent, so a crash mid-page is safe. Text-bearing upserts are marked `pending` for the [embed loop](vector.html) — full-text is searchable before any embedding happens.

The cursor is the SDK's per-space, per-device apply sequence. It is an opaque local ordering key, never comparable across devices.

## Removal

| What happened | Index operation |
|---|---|
| a record deleted or its value cleared | delete the record's documents (every chunk) |
| a record shrank to fewer chunks | delete the trailing chunks, upsert the changed ones |
| any edit to an editor document | delete vanished windows, upsert changed ones, keep the rest |
| the object retyped | prefix delete `objectId:dataset:` for each storage collection the old type owned |
| a part or runtime dataset definition removed | prefix delete `objectId:dataset:` on each object's next change |
| an object deleted | prefix delete `objectId:` |

Every removal rides the same change window as content, so no out-of-band purge can race the cursor. Removing what was never indexed is a no-op, so all operations apply unconditionally.

> **Note.** Definition-removal eviction is lazy: an object that is never touched again keeps stale documents for a removed part or runtime dataset, and a restart forgets which names were retired.

## Rebuilds and the cursor

The pipeline is cursor-driven, and a fresh cursor starts at zero, so a new index walks the whole change feed: a first boot, a deleted `<account-dir>/index/` directory and a dropped space all re-index everything the device holds (and re-embed it). The one thing the cursor does not bring back is a record below it whose documents were evicted: setting the old type again restores an editor body and property values at once (the retype is itself a change to the object), but a chat message or runtime record returns to the index only on its own next write.

For exhaustive reads, use a [query](../database/reading-data.html); the index is for recall, not enumeration.

## Space lifecycle and generations

Account startup opens the index database, then discovers spaces and opens each one in the background, one goroutine per space, so sign-in waits for none of them and a space slow to open delays no other. The space subscription starts before the initial list, so spaces added or removed during startup are still handled. Until a space's worker is up, searches read its index as it stood at shutdown; after a store rebuild or restore (below) that index can name records that no longer exist, until the worker re-aligns it. Shutdown cancels and joins this preparation before closing the index database.

The indexer discovers spaces from the space list and its live subscription: a new space spawns a worker, a removed or deleted space stops it and drops its index storage collection. Each space's cursor is stored next to the SDK's generation for that space. When the SDK store was rebuilt (the generation changed) or an older store was restored under a cursor that ran ahead of it, the worker drops the space's documents and re-indexes from zero rather than leaving the index silently frozen.

## Links

The same pass feeds a second sink. Next to its text, every chunker reports the `any://` edges a record holds — a block's links, a message's mentions and attachments, the values of fields marked `xFormat.links` — and the worker lands them in a per-space link storage collection in the same page transaction, behind the same cursor, so edges leave with their text. This is the index behind `GET …/objects/:objectId/backlinks`, `…/links` and `GET /v1/backlinks` ([objects](../database/objects.html#links-and-backlinks), [links](../modules/links.html)). A page that changed edges publishes a device-scope `links.updated` event naming the affected targets. A space whose link storage collection is missing or on an older layout is rebuilt from the records when its worker starts, without re-embedding anything.

## Watching progress

Long-running index work is reported as device-scope [processes](../realtime/processes.html): `index.fts.<spaceId>` (chunk backlog), `index.embed.<spaceId>` (done/total docs), `index.links_backfill.<spaceId>` (objects), `index.fts_upgrade.<spaceId>` (a space's full-text index rewritten in place on its first open after a layout change, during which index writes wait and a search on that space answers `503 index.not_ready`) and `index.model_download` (bytes). Indexing announces itself only past three seconds of work, so ordinary per-edit updates and a small space's rewrite never appear.

```sh
any process list
```

## Freshness summary

| Leg | Fresh after |
|---|---|
| full-text | the 250 ms debounce plus one page transaction |
| vector | one embed round — nudged after each page, retried every minute on failure |
