---
title: Writing data
description: Property writes keyed by propId, the generic /modify endpoint with $set/$unset/$inc/$addToSet/$pull ops, local-scope writes, record deletes, and the ModifyResult receipt every write returns.
order: 80
aliases:
  - "/database/upsert.html -> #batch-upsert"
---
# Writing data

Writes are purpose-built endpoints, not a generic document PUT: property values go through the owner-scoped `set`, dataset records through `/modify` (or [`/upsert`](#batch-upsert) for repeatable imports), and the [chat](../modules/chat.html) and [editor](../modules/editor.html) modules through their own handlers. Every one of them returns the same `{versionId, changeId, recordIds}` receipt ([The write receipt](#the-write-receipt)) rather than echoing the written body.

## Quick recipes

```sh
# 1. Rename an object (built-in "any" property group)
curl -fsS -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/properties/$OBJ/set/any \
  -H 'Content-Type: application/json' -d '{"patch": {"name": "Dune"}}'

# 2. Insert or update a record in a dataset
curl -fsS -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/modify \
  -H 'Content-Type: application/json' \
  -d '{"objectId":"'$OBJ'","dataset":"'$TYPE'_notes","records":[{"id":"","upsert":true,"ops":[{"type":"$set","path":"","value":{"title":"Idea"}}]}]}'

# 3. Delete a record
curl -fsS -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/delete-records \
  -H 'Content-Type: application/json' \
  -d '{"objectId":"'$OBJ'","dataset":"'$TYPE'_notes","recordIds":["'$NOTE'"]}'
```

Set the object's type and collections before writing custom property values or dataset records — no write creates a missing owner.

## Property values

Values are stored at `record[ownerId][propId]`, the **owner** being the object's type or one of its collections. Write them with the owner-scoped set — `$OWNER` is that id, `$PROP_AUTHOR` / `$PROP_YEAR` a string and a number property declared on it:

```sh
curl -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/properties/$OBJ/set/$OWNER \
  -H 'Content-Type: application/json' \
  -d '{"patch": {"'$PROP_AUTHOR'": "Frank Herbert", "'$PROP_YEAR'": 1965}}'
```

- **Key by `propId`, never by `xKey`.** The server never sees xKeys; a patch keyed by one fails with `property.not_found`. Resolve `xKey → propId` from `GET …/types/:typeId/properties` or `GET …/collections/:collectionId/properties` first.
- **No write creates its own owner.** A value is admitted only while the object has that type or that collection; otherwise the write is refused. Set the type and file the collections first ([Objects](objects.html)).
- The endpoint auto-routes by the property's declared [scope](data-types.html). Every propId in one patch must resolve to the same scope — mixed-scope or unknown keys are rejected.
- A value whose kind differs from the declared `kind` is `400 property.kind_mismatch`; a value that does not fit the property's `xFormat` slug is `400 property.format_violation`.
- Built-in paths use literal keys: `…/set/any` with `{"patch": {"name": "Dune"}}`. A tree move is this route on the wiki collection — `…/set/<wikiCollectionId>` with `{"patch": {"<parentIdPropId>": "…", "<posPropId>": "…"}}` ([Objects](objects.html)).

Initial values ride object create instead — `initialProperties` keyed the same way (see [Objects](objects.html)).

## Dataset records: `/modify`

`POST /v1/spaces/:spaceId/modify` is the generic write over one object's dataset — a batch of records, each a list of ops, all landing in one change. Below, `$TYPE` declares an auto-id runtime dataset `notes` with `title`, `n`, `tags` and `draft` fields, `$OBJ` is of that type and `$NOTE` an existing record in it ([Runtime datasets](runtime-datasets.html) builds one).

```sh
curl -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/modify \
  -H 'Content-Type: application/json' \
  -d '{
    "objectId": "'$OBJ'",
    "dataset":  "'$TYPE'_notes",
    "records": [
      { "id": "", "upsert": true,
        "ops": [
          { "type": "$set",      "path": "",     "value": { "title": "x", "n": 1 } },
          { "type": "$addToSet", "path": "tags", "value": "idea" } ] },
      { "id": "'$NOTE'",
        "ops": [ { "type": "$inc", "path": "n", "value": 1 },
                 { "type": "$unset", "path": "draft" } ] }
    ],
    "traceIds": ["import-42"]
  }'
```

| Op | Effect |
|----|--------|
| `$set` | Assign `value` at `path`. An empty path with an object value sets several top-level keys at once. |
| `$unset` | Remove the field at `path`. |
| `$inc` | Add a number to the field at `path`. |
| `$addToSet` | Append `value` to the array at `path` if absent. |
| `$pull` | Remove `value` from the array at `path`. |

`path` is a dotted field path (`"style.level"` touches one sub-field; `"style"` replaces the object; the empty path with an object value sets several root fields at once). A record with `id: ""` and `upsert: true` is created with a derived id; a named id with `upsert` creates-or-updates; a named id without `upsert` updates only an existing record and rejects a missing one. `traceIds` are opaque labels stored on the change and filterable in history.

`dataset` names a storage collection (`<typeId>_<key>` for a runtime dataset) declared on a part of the object's **type** — otherwise `400 dataset.not_declared` (`400 dataset.unknown` if unserved in the space). Collections never declare datasets.

Module collections (`chat_messages`, `editor_blocks`) use their dedicated handlers for stamped fields and authorship checks, while `/modify` serves runtime datasets and dynamic collections:
- **Pre-apply validation:** Runtime-dataset schema violations (bad id pattern, missing required field, write-once overwrite, wrong field type) fail the entire call with `400 dataset.validation`.
- **Apply-time rejections:** Author-only conflicts, tombstoned ids, and missing strict-update ids appear in the `200` reply's `rejections` array ([Runtime datasets](runtime-datasets.html)).

On a [shared dataset](runtime-datasets.html#shared-datasets) a record `id` — on `/modify` and `/delete-records` alike — is the plain record id, or the `<objectId>/<recordId>` a read returned for a record of the request's own `objectId`. Another object's record is `400 record.wrong_object`, and `recordIds` in the reply carry the `<objectId>/<recordId>` form.

### Local-scope writes

Add `"scope": "local"` to write fields the dataset schema declares `local` — device-only, no DAG change, never synced, still delivered to query/subscribe with a locally-minted `versionId` and an empty `changeId`:

```json
{ "objectId": "<chat>", "dataset": "chat_messages", "scope": "local",
  "records": [ { "id": "<msgId>",
                 "ops": [ { "type": "$set", "path": "unread", "value": false } ] } ] }
```

Constraints (`400 request.schema`): explicit record ids, no `upsert` (local fields annotate records the synced route created), no `traceIds`, and not the `objects` dataset — local property values go through `…/properties/:objectId/set/:ownerId`. An op targeting a non-local field comes back in `rejections`; the reverse — a synced write touching a local field — fails whole with `400 dataset.validation`. `account` scope is not writable here.

## Delete records

```sh
curl -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/delete-records \
  -H 'Content-Type: application/json' \
  -d '{"objectId": "'$OBJ'", "dataset": "'$TYPE'_notes", "recordIds": ["'$NOTE'"]}'
```

A record delete is a sticky tombstone — the id can never be re-created. A later `/modify` addressing it still answers `200`, with a whole-record `rejections` entry (`opIndex: -1`) and nothing stored, so an ensure-by-fixed-id always inspects `rejections`. Subscribers see the id in `removed`. A dataset declared `deleteBy: none` refuses the delete with `409 dataset.undeletable` and writes nothing.

## Batch upsert

`POST /v1/spaces/:spaceId/upsert` ingests a batch of records into a [runtime dataset](runtime-datasets.html) declared with `idRule: user`. Each record is keyed by the id you supply: absent ids are created, present ids are diffed field by field, and identical records are skipped — so re-running an identical batch is a no-op with zero DAG growth.

```sh
curl -fsS -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/upsert \
  -H 'Content-Type: application/json' -d '{
  "objectId": "'$OBJ'", "dataset": "'$TYPE'_articles",
  "records": [
    { "id": "a1", "fields": { "title": "Hello", "body": "First draft" } },
    { "id": "a2", "fields": { "title": "World", "body": "…" } }
  ],
  "pageSize": 500,
  "traceIds": ["import-42"] }'

any upsert $SPACE $OBJ --dataset "${TYPE}_articles" --records @batch.json --page-size 500 --trace-id import-42
```

- `pageSize` splits batches into one CRDT change per page (default 500). On a [shared dataset](runtime-datasets.html#shared-datasets), `id` is the plain record id or `<objectId>/<recordId>` for this `objectId`.
- **Per-record behavior**: absent → created; present with changed `mutableBy: author|any` fields → single-path sets (write-once fields are never rewritten); identical → skipped; tombstoned → rejected (`upsert.record_deleted`).
- **Response (`200` even with per-record rejections)**: `{pages: [{versionId, changeId, recordIds}], created, updated, skipped, rejections: [{index, id, code, reason}]}` where `code` is `upsert.immutable_field`, `upsert.not_author`, `upsert.record_deleted`, or `upsert.rejected`. Whole-call errors: `400 upsert.requires_user_ids`, `400 dataset.unknown`, `400 dataset.not_declared`.
- **Concurrency**: intended for one ingest writer per dataset (scheduled [program](../agents/programs.html) or importer); concurrent creates by different writers converge unless the dataset has write-once fields, stamps, or author gates.

## The write receipt

Every write endpoint returns the same receipt rather than echoing the stored record:

```json
{ "versionId": "<change VersionId>",
  "changeId":  "<changeId>",
  "recordIds": ["<id>"],
  "rejections": [] }
```

| Field | Meaning |
|-------|---------|
| `versionId` | The change's position in the object's DAG on this peer — not comparable across peers. Stamp `_ver.<path> = versionId` on the records you just wrote so the matching live event is recognised as your own and not double-applied. |
| `changeId` | The CID of the change — also the handle for [version history](version-history.html). Empty for local-scope writes. |
| `recordIds` | Mirrors the input record order; `recordIds[0]` is the derived id of a created record. |
| `rejections` | When present, per-op refusals: `{recordIndex, recordId?, opIndex, reason}`. `opIndex: -1` means the whole record was rejected. The write itself succeeded for everything else. |

Read written state back through [`/query`](reading-data.html) or a live [`/subscribe`](../realtime/subscribe.html) stream.

## Idempotency

POSTs are not idempotent: each call produces a new change, so a blind retry of `/modify` after an uncertain response can duplicate an auto-id record or run `$inc` twice. There is no `Idempotency-Key`. The one exception is [`/upsert`](#batch-upsert), where the caller-supplied record id is the idempotency key and an identical re-run writes nothing.

## Preflight, don't hope

- Check the object's `any.type` before a dataset write — a part of that type must declare the storage collection; the wrong type is a `400 dataset.not_declared`, not a silent no-op.
- Resolve property ids from the owner's definitions — the type's or the collection's — and validate kinds client-side.
- Read back through `/query`; never expect a write to echo the record.

## Related

- [Objects](objects.html) — create with `type`, `collections` and `initialProperties`.
- [Editor](../modules/editor.html), [Chat](../modules/chat.html) — the bespoke write handlers.
- [Subscribe](../realtime/subscribe.html) — matching your `versionId` against live frames.
