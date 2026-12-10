---
title: Data model
description: An object has one type, any number of collections and any number of datasets — one shared objects row for its property values plus its own record storage collections, each with a discoverable JSON Schema and per-field scope.
order: 5
---
# Data model

An object is one **type** (what it is), any number of **collections** (what it is filed under) and any number of **datasets** it owns: one row in the space-wide `objects` storage collection for its property values, plus its own record storage collections (`chat_messages`, `editor_blocks`, your own runtime datasets…). Each dataset has its own schema, its own write path and the same read path. A *storage collection* is the place records live — the `dataset` field on a read or write — not something an object is filed under.

## One picture

<svg class="figure" viewBox="0 0 760 284" role="img" aria-label="A Space contains types, collections, and the space-wide objects storage collection. Each Object has one type, zero or more collections, and its own per-object datasets such as editor_blocks, runtime datasets, and payloads.">
<style>
.fig4 .zone{fill:none;stroke:var(--line2);stroke-width:1;stroke-dasharray:4 3}
.fig4 .box{fill:var(--bg1);stroke:var(--line2);stroke-width:1}
.fig4 .mod{fill:var(--bg1);stroke:var(--accent);stroke-width:1}
.fig4 .sub{fill:var(--bg2);stroke:var(--line2);stroke-width:1}
.fig4 .zt{font:500 10px var(--mono);fill:var(--fg3)}
.fig4 .mt{font:500 10px var(--mono);fill:var(--cyan)}
.fig4 .t{font:600 13px var(--sans);fill:var(--fg);text-anchor:middle}
.fig4 .e{font:400 11px var(--mono);fill:var(--fg3);text-anchor:middle}
.fig4 .l{font:400 11px var(--mono);fill:var(--fg2);text-anchor:middle}
.fig4 .a{stroke:var(--fg3);stroke-width:1;fill:none}
.fig4 .h{fill:var(--fg3)}
</style>
<g class="fig4">
<defs><marker id="fig4-arrow" viewBox="0 0 8 8" refX="7" refY="4" markerWidth="8" markerHeight="8" orient="auto"><path class="h" d="M0 0 L8 4 L0 8 z"/></marker></defs>
<rect class="zone" x="8" y="8" width="744" height="268" rx="10"/>
<text class="zt" x="22" y="26">SPACE (encrypted container · ACL · members)</text>
<rect class="box" x="24" y="38" width="194" height="52" rx="8"/>
<text class="t" x="121" y="59">types</text><text class="e" x="121" y="77">layout · parts · built-ins</text>
<rect class="box" x="234" y="38" width="194" height="52" rx="8"/>
<text class="t" x="331" y="59">collections</text><text class="e" x="331" y="77">columns · wiki · bin · miniapp</text>
<rect class="box" x="444" y="38" width="292" height="52" rx="8"/>
<text class="t" x="590" y="59">objects (space-wide)</text><text class="e" x="590" y="77">1 row / object · &lt;ownerId&gt;.&lt;propId&gt;</text>
<path class="a" d="M590 90 V116" marker-end="url(#fig4-arrow)"/><text class="l" x="640" y="107">each object</text>
<rect class="mod" x="24" y="118" width="712" height="144" rx="8"/>
<text class="mt" x="38" y="136">OBJECT (one DAG · unit of sync &amp; CRDT merge)</text>
<rect class="sub" x="38" y="146" width="334" height="44" rx="6"/>
<text class="t" x="205" y="165">any.type = &lt;typeId&gt;</text><text class="e" x="205" y="182">exactly one · gives layout &amp; parts</text>
<rect class="sub" x="388" y="146" width="334" height="44" rx="6"/>
<text class="t" x="555" y="165">any.collections = [&lt;collId&gt;, …]</text><text class="e" x="555" y="182">0..N · extra columns only</text>
<rect class="sub" x="38" y="202" width="216" height="48" rx="6"/>
<text class="t" x="146" y="222">editor_blocks</text><text class="e" x="146" y="239">editor module (document)</text>
<rect class="sub" x="270" y="202" width="220" height="48" rx="6"/>
<text class="t" x="380" y="222">&lt;typeId&gt;_&lt;key&gt;</text><text class="e" x="380" y="239">runtime dataset / chat</text>
<rect class="sub" x="506" y="202" width="216" height="48" rx="6"/>
<text class="t" x="614" y="222">payloads</text><text class="e" x="614" y="239">files (derived child)</text>
</g>
</svg>

Three consequences fall out of this shape:

- **One type, no contest.** The object renders with its type's layout and holds that type's parts — display units such as a document body or a table, each backed by datasets. Setting a type replaces the previous one; there is no inheritance and no primary-type rule to resolve.
- **Collections stack.** Filing an object under a collection adds that collection's property group and nothing else. A movie in the wiki is one object with one type and one collection, carrying three property namespaces — `any`, the movie's and the wiki's.
- **Datasets are per object.** A document's blocks are records *on that object*, not rows in a space-wide blocks table. The one space-wide storage collection every object has a row in is `objects` — the row per object that holds property values and the system stamps. A runtime dataset declared [`shared`](runtime-datasets.html#shared-datasets) keeps every object's records in one storage collection per space, readable across objects, and each record still belongs to the object it is written on.

> **Why it matters.** In a hosted document database you model "a document with comments" as two tables joined by a foreign key, and the server owns both. Here the object *is* the unit of sync and access: its datasets travel with it, merge as CRDTs with it, and are encrypted with the space it belongs to. There is nothing to join across.

## The `objects` storage collection

Every regular object has exactly one row here, `id` = the object id. Values sit at `{ownerId}.{propId}`, where the owner is the object's type or one of its collections; the human property name lives only on the definition, so renaming a property never touches stored values. An `xKey` is a handle you resolve to a `propId` through the definition APIs — never a storage key.

```json
{
  "id": "bafy…obj",
  "any":            { "name": "Heat", "type": "bafy…movie", "collections": ["bafy…wiki"] },
  "bafy…movie":     { "Y9Hxx5xmYmF": ["personA", "personB"], "EwyHGrtTdxB": 1995 },
  "bafy…wiki":      { "Qp3RkT2vLm9": "", "Hs8WnZ4cXb1": "a0", "Fd6JyM7tRe2": false },
  "author":         "A5k…",
  "createdAt":      { "$date": "2026-08-01T10:00:00.000Z" },
  "modifiedAt":     { "$date": "2026-08-05T17:00:00.000Z" },
  "modifiedBy":     "A9t…"
}
```

Cross-object questions ("every movie from 1995", "all pages under this folder") are queries over this storage collection — [Reading data](reading-data.html). Properties are written through the typed set route — [Writing data](writing-data.html). The reserved paths (`any.*`, `_ver`, `_addSeq`, the stamps) are catalogued in [System fields](system-fields.html); the `bafy…wiki` group is the tree — the wiki collection's `parentId` / `pos` / `folder`, ordinary properties like the movie's ([Objects](objects.html)).

## Per-object datasets

A dataset is a Mongo-like record storage collection scoped to one object — or, for a shared runtime dataset, one storage collection per space whose records each belong to one object. Where it comes from decides who defines its shape:

| Storage collection | Contributed by | Schema owner | Write path |
|---|---|---|---|
| `chat_messages` | every object whose type declares a chat part, the general-chat root among them | the server's chat module | `POST …/objects/:o/chat/messages` and friends — [Chat](../modules/chat.html) |
| `editor_blocks`, `<typeId>_<key>` | a type's part declaring the `editor` module (canonical, or namespaced to the type) | the server's editor module | `POST …/objects/:o/editor/:collection/blocks`, the markdown bridge — [Editor](../modules/editor.html) |
| `payloads` | files, on a derived child of the object | the SDK | `POST …/objects/:o/files`; rows read through `POST …/objects/:o/files/query` — [Files](../files/index.html) |
| `<typeId>_<key>` | a runtime dataset declared under a part of a user type (the `records` module) | you, via the declaration | generic `POST …/modify` and `POST …/upsert` — [Runtime datasets](runtime-datasets.html) |

**Datasets come from the type, never from a collection.** A storage collection lives on an object only while its type declares the part that owns it (`400 dataset.not_declared` otherwise — no write sets a type); retyping leaves the old records as orphan data with no write path. So pick the type at create — `$MOVIE` is a type whose part declares the reviews dataset, `$WIKI` the wiki collection from [catalog setup](objects.html#the-wiki-tree):

```sh
curl -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/objects \
  -H 'Content-Type: application/json' \
  -d '{"type": "'$MOVIE'", "collections": ["'$WIKI'"], "initialProperties": {"any": {"name": "Heat"}}}'
```

That single object renders with the movie layout, carries the movie's properties and the wiki collection's columns, and holds the movie's reviews — and each concern is a separate storage collection with separate ordering, indexes and handlers. A type whose part declares a module reserved to the server is carried only by its own root: naming it as `type` is `400 type.reserved_carrier` (no shipped module is reserved).

## One read path for every dataset

`$CHAT` is the [general chat root](../modules/chat.html#finding-the-chat-object); `$OBJ` is the movie above and `$MOVIE` its type.

Whatever produced a dataset, it is read the same way: the per-object query with a `dataset` name, and its `/subscribe` twin for liveness. A [shared dataset](runtime-datasets.html#shared-datasets) is also read across its objects through `POST …/datasets/query` with the `dataset` alone. File rows are the one exception — they sit on a derived child whose id clients never see, so they have their own `…/files/query`.

```sh
curl -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/query \
  -H 'Content-Type: application/json' \
  -d '{"objectId": "'$CHAT'", "dataset": "chat_messages", "sort": ["-_ver.id", "-id"], "limit": 50}'

curl -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/query \
  -H 'Content-Type: application/json' \
  -d '{"objectId": "'$OBJ'", "dataset": "'$MOVIE'_reviews", "filter": {"score": {"$gte": 8}}, "sort": ["-score", "-id"], "limit": 50}'
```

`any query-subscribe $SPACE $CHAT --dataset chat_messages --sort=-_ver.id,-id --limit 50` is the CLI form (its first `snapshot` frame is the read). Aggregation pipelines run over a dataset the same way — [Aggregation](aggregation.html).

## Schemas and scopes

Every dataset the space hosts is discoverable with its JSON Schema:

```sh
curl http://127.0.0.1:2046/v1/spaces/$SPACE/datasets
# → { "datasets": [ { "name": "chat_messages", "module": "chat", "owners": ["<chatRootId>"], "schema": {…} }, … ] }
any datasets $SPACE
```

```json
{
  "type": "object",
  "additionalProperties": true,
  "properties": {
    "text":       { "type": "string",  "x-scope": "synced" },
    "creator":    { "type": "string",  "x-scope": "derived" },
    "createdAt":  { "x-scope": "derived" },
    "unread":     { "type": "boolean", "x-scope": "local" }
  }
}
```

The `x-scope` keyword names the field's scope (`synced`, `derived`, `local`, or `account` — see [System fields](system-fields.html#field-scopes)).

`additionalProperties: true` marks a dynamic dataset: undeclared keys are allowed and default to `synced`. Runtime datasets add behavioral keywords on top — `required`, `x-mutable-by`, `x-stamp`, `x-delete-by`, `x-id`, `x-search` — described in [Runtime datasets](runtime-datasets.html). `owners` on an entry lists the types whose parts declare the storage collection — records exist only on objects of one of those types, or on the definition root itself, which hosts its own records; that is also what the search indexer keys eviction on; `module` names the serving module (`records`, `editor`, `chat`). The SDK's own datasets (`objects`) carry no owners.

Account-wide, `GET /v1/datasets` lists the tech-space system datasets (`spaces`, `profile`, `devices`, …); `spaces` and `profile` are the two the [space list](../realtime/space-list.html) query reads.

> **Note.** A definition is itself an object row: a type carries the marker `__type__` in `any.type`, a collection carries `__collection__`. Both hold the `properties` and `shortIds` datasets that store your property definitions, and a type also holds `datasets`, its parts and dataset declarations. You never write those directly — the types and collections APIs do — but they follow the same model, which is why a definition change is a CRDT write every member converges on. A definition also **hosts its own records and values**, with no flag and no self-membership: because the marker sits in `any.type`, a definition row never matches `{"any.type": "<typeId>"}` or `{"any.collections": "<collectionId>"}`, so member queries need no marker exclusion.

## Related

- [Types and properties](types-and-properties.html) — defining the type an object is, plus property pins and lifecycle.
- [Collections](collections.html) — defining what an object is filed under.
- [Runtime datasets](runtime-datasets.html) — declaring your own storage collections with enforced shape.
- [Derived objects](derived-objects.html) — objects whose ids are computed rather than minted.
