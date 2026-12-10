---
title: Reading data
description: The one read path — POST /query over objects or a dataset — with mongo-style filters, array matching, sort, limit/offset and cursor paging.
order: 50
---
# Reading data

Every read in Any goes through one local query primitive over any-store, the embedded MongoDB-flavoured document store under every space. Send a filter, sort, and limit to get a point-in-time snapshot from disk, or hit the `/subscribe` sibling with the exact same body for a live stream.

## Query objects right now

List the newest active pages in a space without any setup:

```sh
curl -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/objects/query \
  -H 'Content-Type: application/json' \
  -d '{"filter": {"any.type": "page", "any.collections": {"$nin": ["bin", "template"]}},
       "sort": ["-modifiedAt", "-id"], "limit": 20}'
# → {"records": [{"id": "bafy…", "any": {"name": "Dune", "type": "page"}, "modifiedAt": {"$date": "…"}}]}
```

From the CLI: `any query $SPACE --objects --filter '{"any.type":"page"}' --sort -modifiedAt,-id --limit 20`.

## Three scopes

In the per-object and shared examples below, `$OBJ` is an object whose type declares `editor_blocks` (such as a `page`) and `$HOURS` is the shared dataset from [Runtime datasets](runtime-datasets.html#shared-datasets).

| Endpoint | Reads |
|----------|-------|
| `POST /v1/spaces/:spaceId/objects/query` | **Cross-object.** The space's `objects` storage collection — one row per object with its property values keyed `<ownerId>.<propId>` plus `any.*` and the row-root stamps. |
| `POST /v1/spaces/:spaceId/query` | **Per-object.** One dataset of one object (`editor_blocks`, `chat_messages`, a runtime dataset…). Needs `objectId` + `dataset`. |
| `POST /v1/spaces/:spaceId/datasets/query` | **Shared dataset.** Every object's records of one runtime dataset declared `shared`. Needs `dataset`. Each record's `id` is `<objectId>/<recordId>` and `_objectId` names its object. |

All three are POST because a filter does not fit a query string. Each has a `/subscribe` sibling with the same body — see [Subscribe](../realtime/subscribe.html) — and an `/aggregate` sibling for pipelines — see [Aggregation](aggregation.html).

```sh
# plain pages outside the bin, newest edits first
curl -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/objects/query \
  -H 'Content-Type: application/json' \
  -d '{"filter": {"$and": [{"any.type": "page"},
                           {"any.collections": {"$nin": ["bin", "template"]}}]},
       "sort": ["-modifiedAt", "-id"], "limit": 20}'

# the blocks of one document, in order
curl -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/query \
  -H 'Content-Type: application/json' \
  -d '{"objectId": "'$OBJ'", "dataset": "editor_blocks", "sort": ["nav.pos", "id"]}'

# one shared dataset across every object that holds it, latest hours first
curl -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/datasets/query \
  -H 'Content-Type: application/json' \
  -d '{"dataset": "'$HOURS'", "sort": ["-start", "-_objectId", "-id"], "limit": 48}'
```

## Request body

```json
{
  "objectId":     "<oid>",          // per-object only (required there)
  "dataset":      "<name>",         // per-object and shared-dataset (required there)
  "filter":       { "…": "…" },     // mongo-style; omit = match all
  "sort":         ["-_ver.id", "-id"],
  "limit":        50,
  "offset":       0,
  "includeTotal": true,             // adds total + hasNext
  "includeDeleted": false,          // per-object snapshot only: tombstones too
  "projection":   { "any": 1 }      // field paths → 1 include / -1 exclude
}
```

The vocabulary is closed. An unknown key — `"filters"`, say — answers `400 request.unknown_field` listing the accepted set rather than silently querying the whole space. A serialised nil `objectId` (`"null"`, `"undefined"`) is `400 object.id_required`. A per-object read of an object the space does not have answers `404 object.not_found`; the cross-object query just returns zero rows. On an object the space has, a per-object read of a dataset the space does not have — a mistyped name, or one whose declaring part is not on this device — answers `400 dataset.unknown`; one the space has reads as zero rows on an object with no records of it. A shared-dataset read of a dataset that is not declared `shared`, or one the space does not hold, is `400 dataset.not_shared`.

Response:

```json
{ "records": [ { "id": "…", "…": "…" } ],
  "total": 17,          // with includeTotal
  "hasNext": true }     // with includeTotal
```

Without a `projection`, records ship their full stored form, including `_ver` (creation marker plus per-field high-water version ids) and `_deletedAt` / `_traces` when present. `projection` narrows them: a mongo-style map of field paths to `1` (include) or `-1` (exclude), e.g. `{"any": 1, "<typeId>": 1}`. `id` always ships, `_ver` narrows with the fields you asked for, and `{"_ver": -1}` drops it. On a shared dataset, a projection that lists fields to include drops `_objectId` — `id` carries the object — and `{"_objectId": 1}` keeps it. A projection shapes the output only; filter and sort still run over the whole stored row.

## Filter operators

Multiple keys in one filter object are AND-ed. A bare value means `$eq`.

| Group | Operators |
|-------|-----------|
| Comparison | `$eq`, `$ne`, `$gt`, `$gte`, `$lt`, `$lte` |
| Sets | `$in`, `$nin`, `$all` |
| Existence / shape | `$exists`, `$size`, `$type` |
| Elements | `$elemMatch` |
| Logical | `$and`, `$or`, `$nor`, `$not` |
| Strings | `$regex` (with `$options`) |

```json
{ "<ownerId>.<propId>": "Casablanca" }
{ "<ownerId>.<yearPropId>":  { "$gte": 1940, "$lt": 1950 } }
{ "<ownerId>.<titlePropId>": { "$regex": "^The " } }
{ "$or": [ { "<ownerId>.<propA>": 1 }, { "<ownerId>.<propB>": "x" } ] }
```

An operator outside this set is `400 filter.unknown_operator`, with the token in `details.operator` and the supported list in the message; any other malformed filter is `400 filter.invalid`, located by `details.path`. `$and`, `$or` and `$nor` take a non-empty array: an empty one is `400 filter.invalid`.

### Arrays

When a field is an array, the filter compares against its elements:

- a **scalar** means *contains*: `{"any.tags": "food"}`;
- **`$in`** means *intersects*: `{"any.tags": {"$in": ["a", "b"]}}`;
- **`$all`** means *superset*: `{"any.tags": {"$all": ["a", "b"]}}`, and `{"$all": []}` matches nothing;
- **`$elemMatch`** binds its conditions to one element: `{"<ownerId>.<propId>": {"$elemMatch": {"$gte": 80, "$lt": 90}}}`, or on an array of objects `{"$elemMatch": {"sku": "a1", "qty": {"$gt": 2}}}`.

There is deliberately no `$contains` — the scalar spelling already is it. `any.collections` is the array that matters most: `{"any.collections": "<collectionId>"}` lists what is filed under a collection, `$all` demands several at once, `$nin` excludes.

### Type and collection

An object carries one type and any number of collections, so the two filter differently:

```json
{ "any.type":        "<typeId>" }                    // of that type
{ "any.type":        { "$in": ["<t1>", "<t2>"] } }   // of any of those types
{ "any.collections": "<collectionId>" }              // filed under it
{ "any.collections": { "$nin": ["bin", "template"] } } // not in the bin, not a template
```

`any.type` is plain equality on a scalar — no array matching, `$in` for a set. **No marker exclusion is ever needed:** a type definition's row carries `any.type: "__type__"` and a collection's carries `"__collection__"`, never its own id, so a definition never matches a member query even while it hosts its own values and records.

### Dates

Instants filter as instants. Wrap the literal in `{"$date": …}`:

```json
{ "modifiedAt": { "$gte": { "$date": "2026-01-01T00:00:00Z" } } }
```

> **Note.** A bare number or string here does not error — ordering comparisons are bracketed by type, so a bare literal never matches an instant and the filter comes back empty. See [Data types](data-types.html).

### Negation matches absent fields

`$ne`, `$nin`, `$not` and `$exists: false` also match rows that simply lack the field. The `objects` storage collection holds *every* object in the space, type and collection definitions included, so `{"<ownerId>.<propId>": {"$ne": 2}}` returns piles of unrelated rows. Always scope a cross-object query by type or by collection: `{"any.type": "<typeId>", …}`, `{"any.collections": "<collectionId>", …}`.

## Sort

`sort` is an array of dotted paths (`-` prefix for descending), applied left to right — invalid paths answer `400 request.invalid_field` (`details.field: "sort"`). For example, the wiki tree sorts by `["<wikiCollectionId>.<parentIdPropId>", "<wikiCollectionId>.<posPropId>", "id"]` ([Objects](objects.html)), recently modified by `["-modifiedAt", "-id"]`, and creation order by `["-createdAt", "-id"]`. On `/subscribe`, `sort` is required whenever `limit > 0`.

- **Tiebreaks and nulls:** End every sort that can tie with `id` in the same direction as the preceding key. Absent or `null` values sort lowest (first ascending, last descending); arrays sort by min element ascending / max element descending, with empty arrays sorting above scalars (`null < number < string < false < true < array < object`).
- **Client ordering:** Re-apply the same sort client-side after each SSE `changes` batch — map insertion order does not preserve query order.

## Paths

| Path | Where |
|------|-------|
| `<ownerId>.<propId>` | Property values on the `objects` storage collection — both are content-addressed ids, the owner being the object's type or one of its collections, resolved from `GET …/types/:typeId/properties` or `GET …/collections/:collectionId/properties`. |
| `any.type`, `any.collections`, `any.name`, `any.description`, `any.tags` | The universal built-in group. |
| `<wikiCollectionId>.<propId>` — the wiki collection's `parentId` / `pos` / `folder` | Tree placement: ordinary columns of the hidden wiki collection, ids from `POST /v1/catalog/wiki/setup` ([Objects](objects.html)). |
| `author`, `createdAt`, `modifiedAt`, `modifiedBy`, `spaceId` | Derived row-root stamps (`objects` storage collection only). `modifiedAt` is indexed; the rest, `modifiedBy` included, are scans. |
| `_ver.id` | The record's creation version id — the logical DAG order of one object's records. |
| `id` | The record id; `<objectId>/<recordId>` on a shared dataset. |
| `_objectId` | The object a shared dataset's record belongs to. |

A path continues into an object value's fields, in filter and sort alike: `<ownerId>.<propId>.from` is a `period`'s start, `<ownerId>.<propId>.amount` a `money` amount.

A type's or collection's `xKey` is a client-side label, never a server path.

## Paging

**`offset` / `limit`** is fine for a frozen snapshot. It floats on a live storage collection: row 50 becomes row 51 the moment something lands ahead of it, so paging across writes skips and repeats rows.

**A growing window** loads more by reading again at `offset: 0` with a larger `limit`.

**Cursor paging** does not float under inserts: filter past the last row on the indexed sort field (`$lt` on a descending sort, `$gt` on an ascending one) and keep the same sort. A row whose sort key changes mid-pass moves relative to the cursor, so the pass can miss it or return it twice — an edited object jumps past a `modifiedAt` cursor. A field that can tie carries an `id` tiebreak in both `sort` and the filter, in the last key's direction: `-x` pairs with `-id` and `$lt`, an ascending field with `id` and `$gt`. A mismatched direction, or a sort without `id`, skips and repeats rows at a page boundary inside a tie. Ids compare as byte strings: a fixed order for the tiebreak, never a time order. The cursor values are the last row's values exactly as it returned them.

For chat that field is `_ver.id`, assigned at creation and untouched by edits. The records one change creates share it, as when a batch of messages is written through `…/modify`, so chat carries the tiebreak too. Chat pages backward from the oldest message held with

```json
{ "objectId": "<chat>", "dataset": "chat_messages",
  "filter": { "$or": [
    { "_ver.id": { "$lt": "<oldest._ver.id>" } },
    { "_ver.id": "<oldest._ver.id>", "id": { "$lt": "<oldest.id>" } } ] },
  "sort": ["-_ver.id", "-id"], "limit": 50 }
```

`_ver.id` orders one object's records only. Records of different objects share no version order, so across a shared dataset the cursor is a declared field that a declared [index](indexes.html#runtime-datasets) leads with.

On `objects` rows `_ver.id` repeats and orders nothing either; the cursor is the sort field. `modifiedAt` holds whole seconds, so rows tie often. Sort `["-modifiedAt", "-id"]` and carry the `id` tiebreak into the cursor filter, next to the first page's own filter; the `modifiedAt` value is the `{"$date": …}` object the row returned, since a bare number matches nothing.

```json
{ "sort": ["-modifiedAt", "-id"], "limit": 50,
  "filter": { "$and": [
    { "any.type": "page" },
    { "$or": [
      { "modifiedAt": { "$lt": { "$date": "<last.modifiedAt>" } } },
      { "modifiedAt": { "$date": "<last.modifiedAt>" }, "id": { "$lt": "<last.id>" } } ] } ] } }
```

A sort with several keys pages on an `$or` with one arm per key, `id` the last: arm *i* holds every key before *i* equal to the last row's value and key *i* past it. Past a descending key is `{"$or": [{"k": {"$lt": v}}, {"k": null}]}` — missing and `null` sort after every value there, and `$lt` / `$gt` never match them; past an ascending key is `{"k": {"$gt": v}}`. When the last row lacks the key, equality is `{"k": null}`, past it ascending is `{"k": {"$ne": null}}`, and descending that arm is dropped. For example, paging `["-priority", "createdAt", "id"]` past `{priority: 2, createdAt: {"$date": "2026-09-01T00:00:00Z"}, id: "obj_9"}`:

```json
{
  "sort": ["-priority", "createdAt", "id"],
  "limit": 50,
  "filter": {
    "$or": [
      { "$or": [ { "priority": { "$lt": 2 } }, { "priority": null } ] },
      { "priority": 2, "createdAt": { "$gt": { "$date": "2026-09-01T00:00:00Z" } } },
      { "priority": 2, "createdAt": { "$date": "2026-09-01T00:00:00Z" }, "id": { "$gt": "obj_9" } }
    ]
  }
}
```

The cursor holds for a key with one value per row, of one kind across rows; a list sorted on a multi-value property grows its window instead.

`includeTotal` counts every filter match, ignoring `limit` and `offset`, from the same read as the page; `hasNext` is `offset + len(records) < total`. For counts per group, use a `$count` / `$group` [aggregation](aggregation.html).

## Tombstones

A deleted record is a tombstone: its content is wiped, its id is burned, and every read skips it. A per-object `/query` snapshot with `"includeDeleted": true` returns tombstones next to live rows, told apart by `_deletedAt` — the probe a writer of caller-supplied ids uses to find the highest id ever used (`"sort": ["-id"], "limit": 1`). The flag is refused on `/subscribe` (`400 request.invalid_field`) and unknown on `objects/query` (`400 request.unknown_field`), where a deleted object leaves no row.

## CLI

`any query-subscribe` is the CLI form of all three scopes — it prints one JSON object per SSE frame, so the `snapshot` frame is the one-shot read, and it keeps listening until you stop it:

```sh
any query-subscribe $SPACE $OBJ --dataset editor_blocks --sort nav.pos,id
any query-subscribe $SPACE --properties --filter '{"any.type": "page"}' --sort -modifiedAt,-id --limit 20
any query-subscribe $SPACE --all-objects --dataset $HOURS --sort -start,-_objectId,-id --limit 48
```

## Related

- [Indexes](indexes.html) — which of these paths are cheap.
- [Subscribe](../realtime/subscribe.html) — the same body, live.
- [Aggregation](aggregation.html) — counts and rollups server-side.
