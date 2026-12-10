---
title: Upload, download & delete
description: Attach raw file bytes to an object, stream verified plaintext with Range support, list payload rows, and delete files with variant cascade.
order: 10
aliases:
  - /files/uploading.html
  - /files/downloading.html
  - "/files/deleting.html -> #deleting-files"
---
# Upload, download & delete

Attaching, reading, and deleting files operate directly against the object and space: raw HTTP bytes in, verified plaintext bytes out with `Range` support, and synced CRDT metadata for names, variants, and deletions.

## Uploading (`attach`)

Attaching a file is a single `POST` whose **raw request body is the file** — no JSON envelope, no multipart — and is exempt from the 1 MB JSON body limit:

```sh
curl -X POST -T photo.jpg -H 'Content-Type: image/jpeg' \
  "http://127.0.0.1:2046/v1/spaces/$SP/objects/$OBJ/files?name=photo.jpg"
```

```sh
any file attach $SP $OBJ photo.jpg            # name defaults to basename; server resolves mime (--name, --mime override)
cat photo.jpg | any file attach $SP $OBJ -    # stdin
```

Metadata rides outside the body:

| Where | Stored as |
|-------|-----------|
| `Content-Type` header | the file's `mime`, trusted except `text/plain`, which the extension refines (`.md` → `text/markdown`). Absent or `application/octet-stream` triggers detection from magic numbers or extension |
| `?name=` | user-facing `name`; binary content without an extension gains the extension implied by its resolved mime |
| `?variant=` + `?variantOf=` | alternate representation (such as `thumb`) attached to an existing `fileId` on the same object (both or neither; `400 file.variant_invalid` otherwise) |

The reply is a `FileInfo` JSON object containing `fileId` (per-attach handle), `objectId`, `rootCid` (content address of encrypted bytes; absent for inline files; shared across identical attaches in a space), `size`, `inline`, `durable`, `cached`, `name`, `mime`, and optional `variant`/`variantOf`. Unknown `objectId` answers `404 file.not_found`; a deleted object answers `410 object.deleted`.

### Inline vs. DAG tiers

- **Inline (< 4096 bytes):** bytes sit inside the sealed CRDT row, sync with it, and are born `inline: true`, `durable: true`.
- **DAG (≥ 4096 bytes):** bytes are encrypted, chunked into a content-addressed DAG, stored locally as one CARv2 per `rootCid`, and queued for background backup (`durable: false` unless those bytes are already durable in the space). Attach never blocks on the network; peers over LAN or P2P can fetch local bytes immediately, and the persistent backup queue retries across restarts.
- **Per-space deduplication:** attaching identical bytes in the same space shares one local CAR (`rootCid`) under distinct `fileId`s.

> **Why it matters.** Attach is offline-first: registration completes in the local CRDT immediately, while network backup catches up asynchronously without failing offline writes.

### Referencing files in data

Store `fileId` (plus denormalized `name`, `mime`, and `size` for instant UI rendering) in records, or embed an [`any://f/` link](../modules/links.html) in markdown or chat attachments:

```
![sunset](any://f/<spaceId>/<fileId>)
```

## Downloading content

```sh
curl -o photo.jpg "http://127.0.0.1:2046/v1/spaces/$SP/files/$FILE/content"
curl -o thumb.jpg "http://127.0.0.1:2046/v1/spaces/$SP/files/$FILE/content?variant=thumb"
```

```sh
any file download $SP $FILE > photo.jpg      # raw bytes on stdout
any file download $SP $FILE -o photo.jpg     # writes file, prints JSON receipt
any file download $SP $FILE --variant thumb
```

The endpoint serves verified plaintext with the stored `Content-Type`, `Content-Disposition: inline; filename=…`, `Content-Length`, and seekable **`Range` / 206** mapped directly to DAG offsets so `<img>` and `<video>` tags stream and scrub without downloading prefixes.

### On-demand fetches and `409 file.not_available`

When bytes are not yet local, the server streams blocks from reachable peers first (LAN when `p2p.enabled`, or global P2P space peers starting with the author's devices) and falls back to the network's public read base for durable files. Every fetched block persists locally.

If neither a peer nor the read base can serve the first byte yet, the request answers `409 file.not_available` immediately rather than hanging. Treat this as a retry-later state: wait for `networkSign` on `…/files/query/subscribe` or `durable: true` on `GET …/files/:fileId` ([Durability & cache](durability-and-cache.html)). Active downloads interrupted by shutdown, account switch, or peer drop close mid-stream and resume via `Range`.

## Listing files

Two read paths serve different UI needs:

- **Typed member view:** `GET /v1/spaces/:spaceId/files?objectId=$OBJ&limit=N` and `GET …/files/:fileId` (`any file list`, `any file get`) unseal `name`, `mime`, and variant metadata. `?limit=` caps the response rather than paginating.
- **Windowed payload-row query / subscribe:** `POST /v1/spaces/:spaceId/objects/:objectId/files/query[/subscribe]` (`any file query-subscribe`) uses the standard [query](../database/reading-data.html) and [subscribe](../realtime/subscribe.html) windowing over cleartext fields (`id`, `rootCid`, `size`, `networkSign`, `objectId`). Join sealed names via `GET …/files/:fileId` for visible rows. Returns `404 file.not_found` until the object's first attach (treat as empty).

## Deleting files

```sh
curl -X DELETE "http://127.0.0.1:2046/v1/spaces/$SP/files/$FILE"   # → 204
any file delete $SP $FILE --yes
```

Deleting a file removes its `payloads` CRDT row in one synced change:

- Live `…/files/query/subscribe` streams emit a `removed` frame with `reason: "deleted"` (whereas `"displaced"` means the row merely left the window). `GET …/files` and `…/files/stats` update once synced.
- **Variants cascade:** deleting an original automatically deletes all sibling variants (`thumb`, etc.).
- **Local and network bytes:** pending backup/pin jobs cancel immediately and the content reference is dropped; local CAR bytes are reclaimed later by cache sweeps ([Durability & cache](durability-and-cache.html#account-wide-cache-controls)), while shared content from deduplicated attaches keeps its CAR. The network backup has no delete RPC; coordinator accounting stops counting deleted rows after sync.
- **Not idempotent over HTTP:** deleting an unknown or already-deleted `fileId` returns `404 file.not_found`. UI retries should treat `404` as success; references stored in your own objects/blocks remain yours to clean up.
