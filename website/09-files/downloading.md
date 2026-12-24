---
title: Downloading
description: Read file bytes as a regular HTTP resource — mime, filename, Range/206, on-demand network fetch — and list files with names or as live rows.
order: 20
---
# Downloading

The content endpoint serves a file's verified plaintext as an ordinary HTTP resource. Point an `<img>` or `<video>` tag at it and let the browser stream and seek; there is no client-side decryption step — the server on your device does the unsealing.

## Content

```bash
curl -o photo.jpg "http://127.0.0.1:2046/v1/spaces/$SP/files/$FILE/content"
curl -o thumb.jpg "http://127.0.0.1:2046/v1/spaces/$SP/files/$FILE/content?variant=thumb"
```

```bash
any file download $SP $FILE > photo.jpg      # raw bytes on stdout
any file download $SP $FILE -o photo.jpg     # writes the file, prints a small JSON receipt
any file download $SP $FILE --variant thumb
```

The `thumb` request needs a [variant](uploading.html#variants) attached to the original.

The response carries the stored mime as `Content-Type` (octet-stream fallback — the type is resolved at attach, never here), `Content-Disposition: inline; filename=…` from the stored name, `Content-Length`, and full **`Range` / 206** support. The underlying reader is seekable and seeks map to DAG offsets, so scrubbing a video does not download the prefix. Browser tags work directly:

```html
<img   src="http://127.0.0.1:2046/v1/spaces/SP/files/F1/content">
<video src="http://127.0.0.1:2046/v1/spaces/SP/files/F2/content" controls>
```

> **Note.** A tag cannot send a header. When the server [requires tokens](../operations/security-model.html#requiring-tokens), an app that owns a managed server [signs the URL](../operations/security-model.html#file-links). A client of a standalone one requests the content with `Authorization: Bearer <token>`.

## When the bytes are not local

Content that is not yet local streams in on demand, and every fetched block persists — repeated reads accrete toward a complete local copy. The SDK reads from a peer that holds the complete file first — on the local network (`p2p.enabled`, on by default) or over global p2p, where a file that is not durable gets peers of its space dialed for it, its author's devices first — and otherwise from the network's public read base, which serves durable files only. So an `inflight` file can already be readable from a peer; try the content GET as soon as the row appears. To fetch a whole file ahead of time, [pin](cache.html) it.

A request whose first byte is neither local nor fetchable yet answers **`409 file.not_available`** — never a `200` followed by nothing, also for a file this device holds in part:

```json
{ "error": { "code": "file.not_available", "message": "…", "details": { "spaceId": "…", "fileId": "…" } } }
```

This is a retry-later resource state, not a fault: no reachable peer holds the bytes, and either the file is not durable yet (its sender's backup has not completed), the network advertises no public read base for fetches, or the public read cannot be reached (offline, DNS failure) or answers 429 or 5xx. The signal that it became fetchable is the payload row gaining `networkSign` — an `updated` frame on `…/files/query/subscribe`, or `durable: true` on a re-GET of `…/files/:fileId`; for a file that is already durable, the device's network coming back. Wait for that event rather than polling in a loop; see [status and durability](status-and-durability.html).

Downloads are plain HTTP responses, not SSE. One whose source goes away after the first byte is cut short, and one in flight when the server stops or switches accounts is cut a second later, even if the client stopped reading. Either way the client retries with a `Range` from where it stopped.

> **Why it matters.** The same URL works with the network down, as long as the bytes are local — and once fetched, they stay. A member who opened a photo once on a train keeps it without any "make available offline" step, because the local store is the primary copy, not a cache in front of someone else's server.

## Listing files

Two read paths, for two needs:

**Typed member view** — the normal client path, with the sealed name and mime unsealed:

```bash
curl "http://127.0.0.1:2046/v1/spaces/$SP/files?objectId=$OBJ"
curl "http://127.0.0.1:2046/v1/spaces/$SP/files/$FILE"
```

```json
{ "files": [ { "fileId": "…", "objectId": "…", "rootCid": "bafy…", "size": 482113,
               "inline": false, "durable": true, "cached": true,
               "name": "photo.jpg", "mime": "image/jpeg" } ] }
```

`any file list $SP [--object OBJ] [--limit N]` and `any file get $SP $FILE` are the CLI forms. `?limit=` caps the response; it is not a pagination cursor — for an ordered, paged list on one object use the payload query below and join names from typed GETs.

**Windowed payload-row query / subscribe** — the generic snapshot + SSE primitive over one object's rows, for live per-object file lists:

```bash
curl -N -X POST "http://127.0.0.1:2046/v1/spaces/$SP/objects/$OBJ/files/query/subscribe" \
  -H 'Content-Type: application/json' -d '{"sort": ["-_ver.id", "-id"], "limit": 50}'
```

Body and frames are identical to every other [query](../database/reading-data.html) and [subscribe](../realtime/subscribe.html): `filter`, `sort`, `limit`, `offset`, `includeTotal`; `ready` → `snapshot` → `changes`; a positive `limit` on the subscribe requires a `sort`. It exists because the `payloads` dataset lives on a derived child object whose id clients don't know, so the generic `/query` cannot reach it. Rows expose the **cleartext fields only** — `id`, `rootCid`, `size`, `networkSign`, `objectId` — never name, mime or key; read names with `GET …/files/:fileId` for the rows shown. It returns `404 file.not_found` until the object's first attach (the backing dataset materializes then) — treat that as an empty list.

> **Note.** A file another member attached shows up as an `added` row on this stream, and the moment it becomes fetchable shows up as an update on the same row when `networkSign` lands. That is the receive-side signal — not the per-space status stream, which reports local transitions only.
