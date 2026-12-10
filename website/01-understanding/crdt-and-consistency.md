---
title: CRDTs and consistency
description: How Any turns encrypted changes into rows — datasets, records, per-path LWW on DAG order, the `_ver` gate, handlers, tombstones, and a comparison with transactional databases.
order: 40
aliases:
  - /understanding/record-crdt.html
---
# CRDTs and consistency

Any never rejects a write because someone else wrote first, and never shows two members different final states. It gets there with a narrow record CRDT: per-path last-writer-wins over a causal DAG, paired with a few commutative ops and deterministic handlers that run identically on every peer.

## Datasets, records, ops

```
object (one any-sync tree)
└── dataset  "chat_messages"          named storage collection; one handler
    └── record  { id, …fields, _ver } anyenc document
        └── op   $set / $unset / $addToSet / $pull / $inc / $incGated / delete
```

Every write (`/modify`, a chat send, a block patch, a property set) becomes one **change** appended to the target object's DAG, scoped to one dataset and one or more records. Each change carries `prevIds` (causal parents), the ops keyed by dotted paths, the author's signature, and the read-key id; its content-addressed CID is the `changeId` returned by every write and used for [version history](../database/version-history.html).

There is no `insert`. A record is created by an `upsert: true` change; a strict (default) modify on an absent id is a no-op, so a typo never conjures a record. Reserved top-level names (`id` and `_`-prefixed fields) are rejected before apply. If a record change leaves `id` empty, the SDK derives a globally unique ~11-character id from the change CID (`DeriveRecordId(changeId) = base58(xxh3-64(changeId))`, appending `:1`, `:2`, … for batches), which is why `recordIds[0]` and `propId` look the way they do.

## Ordering: DAG order and `_ver`

Each peer's any-sync assigns every change it holds a lexicographically sortable `versionId`:

- **Causal** — a change always sorts after its `prevIds`.
- **Deterministic** — concurrent branches resolve the same relative order on every peer once both branches arrive.
- **Peer-local in spelling** — two peers may spell the same change with different `versionId` strings. Compare versionIds only within one peer, within one object.

Each record stores `_ver`, a map from field path to the `versionId` of the last write that landed there:

```json
{ "id": "m1", "text": "hello", "edited": true,
  "_ver": { "id": "!A0", "text": "!C4", "edited": "!C4" } }
```

Applying a `$set` or `$unset` op is a per-path gate:

```
if incoming.versionId > record._ver[path]:  write the value, _ver[path] = incoming.versionId
else:                                       skip this path
```

`_ver` is a tree (`a.b` stamps that leaf; a whole-object `$set` of `a` collapses the subtree with a `*` default while preserving newer sub-leaves). `_ver.id` is the **creation marker**, updated only downward (`min`), so sorting by `["-_ver.id", "-id"]` gives a stable creation order on every peer.

### Worked merge: two concurrent edits

Devices A and B both hold message `m1` (`_ver.text = "!B2"`), then edit offline:

```
A:  $set text = "meet at 10"     → change cA, parents [c0]
B:  $set pinned = true           → change cB, parents [c0]
```

Suppose DAG order puts `cA` before `cB`. A applies `cA` (`!C3`) then `cB` (`!C4`); B applies `cB` (`!C3`) then receives `cA`, which sorts earlier so B assigns it `!C2z`. Both touch different paths, so both writes survive on both devices:

```
A: text ← "meet at 10" (!C3)   then pinned ← true (!C4)
B: pinned ← true (!C3)         then text ← "meet at 10" (!C2z)
both: { "text": "meet at 10", "pinned": true }
```

If both wrote to `text`, DAG order picks one winner everywhere with no error surfaced to either author.

## Merge rules by op

| Op | Gated by `_ver`? | Updates `_ver`? | Behavior under concurrency |
|----|------------------|-----------------|--------------------------|
| `$set`, `$unset` | yes | yes | Last writer in DAG order wins, per path. |
| `$addToSet`, `$pull` | yes (vs newer `$set`) | no | Commutative — concurrent adds all land (concurrent add + pull of the same element has no per-element guarantee). |
| `$inc` | yes (vs newer `$set`) | no | Commutative counter — both increments apply. |
| `$incGated` | yes | yes | LWW on post-increment value; not convergent under arbitrary order. |
| `delete` | — | collapses to `{id, "*"}` | **Delete wins absolutely.** Tombstone `{id, _deletedAt, _ver: {id, "*"}}` stays so late modifies are rejected rather than resurrecting the record. |

## Handlers, scopes, and the `DataVersion` gate

Every dataset has a **handler** (built-in `chat`/`editor`/`objects`, or a generic schema handler for [runtime datasets](../database/runtime-datasets.html)). Its `BeforeCreate`, `BeforeModify`, and `BeforeDelete` hooks run identically inside the apply transaction on every peer, reading only causal/convergent state so verdicts never diverge. A handler can also `Derive` same-record stamps (`creator`, `createdAt`) or `Project` sibling writes on the same object.

Rejections are **op-granular and never fatal on the apply path**: an invalid op or a write onto a tombstone is dropped and returned to the local writer in `rejections`, while the remaining ops commit. Fields carry a **scope**: `synced` rides the DAG, `derived` is handler-only, `local` stays on one device, and `account` syncs via the [tech space](tech-space.html); inbound DAG ops targeting `local` or `account` paths are dropped on every peer.

Every change also carries a **DataVersion** (e.g. `chat_messages-v6` or `<typeId>:<shortId>` for runtime datasets). If a peer has not yet received the handler or schema revision a change names, it **parks** the change in `_detached` (invisible to queries) and replays it once the schema arrives — guaranteeing "schema first, then data" regardless of sync order.

Three peer-local counters track apply state on each device (never compared across peers): `versionId` (per-path write order), `_addSeq` (tree-to-store restore watermark), and `_applySeq` (feed cursor for the [search indexer](../search/indexing.html), including local/account writes).

## Versus transactions

| Property | Transactional DB (Postgres, hosted backend) | Any |
|----------|---------------------------------------------|-----|
| Can a write fail from contention? | Yes — serialization failure, OCC mismatch | No. Writes always commit locally; only schema/handler validation or tombstones reject. |
| Read-your-writes | Yes | Yes, on the writing device. |
| Cross-record atomicity | Spans rows and tables | One change spans records of one object's dataset batch; nothing spans objects. |
| Cross-writer invariants (e.g. balance ≥ 0) | Enforced under lock | Not enforceable across offline writers; model counters with `$inc` or accept independent decrements. |
| Conflict visibility | Loser retries | Silent per-path LWW; deleted records reject later writes. |

> **Why it matters.** Transactions buy invariants by making writers wait for an online authority. Any's model buys writes that never block offline, provided records are designed so concurrently edited fields are separate paths, counters use `$inc`, and deletes are final.

## What this means for a client

- **Write narrowly.** `$set` only the path you changed (`style.checked`), not the whole record; the editor's markdown `PATCH` exists for this reason ([Editor](../modules/editor.html)).
- **Stamp your own writes.** Capture the returned `versionId` to recognize your own updates in live subscription deltas ([Subscriptions](../realtime/subscribe.html)).
- **Never fence on clocks.** `modifiedAt` and `createdAt` reflect the author's clock; sort by `_ver.id` for creation order and use `-modifiedAt` for display recency only.
- **Treat a tombstone rejection as final.** Recreate under a new id if needed.
- **Keep `local` scope outside the CRDT.** `local` fields mint local versions, never enter the DAG, and never sync ([System fields](../database/system-fields.html)).
