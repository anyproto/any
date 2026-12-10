---
title: Durability & cache
description: File durability states, local status streams, receiver fetch signals, pinning for offline use, offloading, and cache reclamation.
order: 20
aliases:
  - /files/status-and-durability.html
  - /files/cache.html
---
# Durability & cache

A file is registered in the CRDT the instant attach returns; it becomes *durable* once the network holds a verified backup. Local bytes are authoritative until durable, at which point they behave as an evictable cache.

## Durability states

| State | Meaning |
|-------|---------|
| `durable` | verified network-custody receipt (`networkSign`) is recorded, or the file is inline (`< 4096 B`) |
| `inflight` | registered in the CRDT; background upload queued, running, or driven by another peer |
| `limited` | backup refused because the charged storage pool is full (space owner's pool on shared spaces; uploader's pool on 1-1 spaces — check `GET /v1/account/limits`); retried slowly or via `retry` |

Another writer device that downloads an `inflight` file in full queues the backup itself after 45–90 seconds; whichever device finishes first writes `networkSign`.

## Reading status and local transitions

```sh
curl "http://127.0.0.1:2046/v1/spaces/$SP/files/$FILE/status"   # {fileId, objectId, state, cached, attempts?, lastErr?}
curl "http://127.0.0.1:2046/v1/spaces/$SP/files/stats"           # {total, durable, inflight, limited}
any file status $SP $FILE
any file stats $SP
```

Hold `GET /v1/spaces/:spaceId/files/subscribe` (`any file subscribe $SP`) to stream local state changes (`event: ready`, `status`, `lagged`, `closed`). On `lagged` or after reconnecting from `closed`, re-read `stats` rather than maintaining client-side counters.

`POST /v1/spaces/:spaceId/files/:fileId/retry` (`any file retry $SP $FILE` → `204`) schedules pending backup work immediately — useful after freeing storage quota for `limited` files.

> **Note.** `GET …/files/subscribe` reports **local transitions only**. To learn when another member's upload becomes durable and fetchable over the read base, watch `POST …/objects/:objectId/files/query/subscribe` for `networkSign` landing on the payload row (or re-read `GET …/files/:fileId` for `durable: true`).

## Pinning and offloading

Once a file is durable, local bytes can be fetched proactively or dropped safely:

```sh
curl -X POST "http://127.0.0.1:2046/v1/spaces/$SP/files/$FILE/pin"       # background fetch to cached: true (204)
curl -X POST "http://127.0.0.1:2046/v1/spaces/$SP/files/$FILE/offload"   # drop local bytes while keeping row (204)
any file pin $SP $FILE
any file offload $SP $FILE
```

- `pin` persists across restarts and emits a `status` frame once `cached: true`.
- `offload` fails with `409 file.not_durable` if the local copy is still the only durable backup (peer availability alone does not satisfy this check), is a no-op on inline files, and drops bytes for every deduplicated `fileId` sharing that `rootCid` in the space (all remain refetchable).

> **Why it matters.** Because remote copies stay encrypted under the space key, offloading local bytes on mobile or constrained devices reclaims disk safely without trusting a server with plaintext.

## Account-wide cache controls

The `/v1/files/cache*` endpoints manage file storage across all spaces on the device (`any file cache size | free | sweep`):

| Method | Path | Purpose |
|--------|------|---------|
| `GET` | `/v1/files/cache` | `{"size": <bytes>}` — total bytes held by complete and partial file copies |
| `POST` | `/v1/files/cache/free` | `{"bytes": N}` → `{"freed": M}` — LRU eviction of safe-to-drop (durable or unreferenced) bytes |
| `POST` | `/v1/files/cache/sweep` | one safety pass (`204`) — prunes deleted file references, unreferenced CARs past grace, and stale partials |

**No background GC by default:** periodic sweeps run only when `files.gcInterval` is configured in [Configuration](../operations/configuration.html). Otherwise reclamation is caller-driven, which means bytes of deleted files wait for a manual `sweep` (past the grace period so sync never races deletion). Deleting an entire space offloads all of its file bytes immediately.

> **Note.** `free` and `offload` affect only the local copy — network backups and `durable` status never change.
