---
title: Bundles
description: Register what a space has installed — one root per bundle, adopted or installed, optionally derived so it can never fork — and resolve the losers when two devices installed apart.
order: 50
---
# Bundles

A bundle is one thing installed into a space — a chat, an app's setup, a marketplace package — registered as one root object under a permanent id, with every setup object derived from that root. One converged id names the whole install, so every member and device reads and writes the same objects instead of each creating their own.

## Install or adopt in one call

Ensure a custom bundle (returns the existing winner with `installed: false` if another device already installed it, or installs it with `installed: true`):

```sh
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/bundles \
  -H 'Content-Type: application/json' \
  -d '{"id": "notes/v1", "name": "Notes", "xKey": "notes", "hidden": true,
       "parts": [{"key": "body", "datasets": [{"module": "editor"}]}]}'
# → {"bundle": {"id": "notes/v1", "rootId": "bafy…", "losers": [], "derived": false}, "installed": true}
```

For built-in first-party apps (`general-chat`, `wiki`, `bookmarks`, `tasks`, `crm`, …), install them straight from the server's catalog with `POST /v1/catalog/<usecase>/setup` — see [Catalog](catalog.html).

## Why a registry

Clients that each `create a chat object if none exists` leave a space with two or three parallel chats, most visibly in a one-to-one. The registry (the `bundles` dataset on the space's index object) is the convergence point: when two devices install concurrently it converges on one deterministic winner and lists the rest as losers. Clients register their own bundles; the server enforces the timing of deleting a losing root, and owns one id namespace — ids under `system:` are installed only through its embedded [catalog](catalog.html) (`409 bundle.reserved` on a client ensure).

## Endpoints

```
POST   /v1/spaces/:spaceId/bundles                        → 200 { bundle, installed }
GET    /v1/spaces/:spaceId/bundles                        → 200 { bundles: [...], synced }
GET    /v1/spaces/:spaceId/bundles/:bundleId              → 200 { bundle, synced }
POST   /v1/spaces/:spaceId/bundles/:bundleId/resolve      → 204
DELETE /v1/spaces/:spaceId/bundles/:bundleId              → 204
POST   /v1/spaces/:spaceId/bundles/:bundleId/children     → 200 { objectId }
```

Reads answer only from a registry that has reached this device (the registry gate, below), so a read that answers is definitive: an absent bundle is not installed, and `synced` is true. `synced: false` remains only in a 1-1 space whose convergence wait ran out, where absence is provisional.

Bundle ids carry a slash — the version suffix is part of the id (`favorites/v1`), and ids are permanent, so a successor install takes a new one. In a path segment the slash is percent-encoded: `/bundles/favorites%2Fv1`. Request bodies take the id verbatim.

## Ensure: adopt or install

```sh
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/bundles \
  -H 'Content-Type: application/json' -d '{"id": "notes/v1", "name": "Notes", "xKey": "notes", "hidden": true,
       "parts": [{"key": "body", "datasets": [{"module": "editor"}]}]}'
```

```json
{ "bundle": { "id": "notes/v1", "rootId": "bafy…", "roots": ["bafy…"], "losers": [], "derived": false },
  "installed": true }
```

| Body field | Meaning |
|------------|---------|
| `id` | the whole identity — an app slug, a marketplace id, a versioned convention; ≤256 B |
| `name` | stamped as `any.name` on the root; ≤1024 B |
| `rootType` | the root's one type; must exist in the space. **Required when the body declares nothing** (`400 request.missing_field`; `page` for a plain root) and refused next to a declaration — a declaring root's type slot holds its own marker |
| `rootCollections` | collections the root is filed under; each must exist in the space; ≤32 |
| `rootProperties` | initial property values keyed by owner — `rootType` or one of the collections — validated against their descriptors; ≤64 KiB |
| `parts` | parts of the root type (`typeId = rootId`) — the [modules](../modules/index.html) and records datasets (`<rootId>_<key>`) objects of that type hold; ≤32; the same draft shape as `POST …/types/:typeId/parts`. Refused with `collection` |
| `properties` | property definitions on the root definition, each with an `xKey` its id derives from — two devices installing apart mint one column per handle; ≤64; the same draft shape as `POST …/types/:typeId/properties` |
| `xKey` | the definition's handle, unique among the space's types **and** collections; `409 type.xkey_conflict` |
| `collection` | `true` declares a **collection** instead of a type: `properties` are its columns, `parts` and `layout` are refused |
| `layout` | the root type's rendering slice, as on `POST …/types`; refused with `collection` |
| `hidden` | keeps the root definition out of `GET …/types` / `GET …/collections` — ask for it when the root only hosts its bundle's own records |
| `derived` | install on the root derived from the bundle id (below) |

A bundle may declare a definition on its root — `parts`, `properties` or an `xKey` make the root a **type** (`any.type` holds the `__type__` marker, `typeId = rootId`), and `collection: true` makes it a **collection** (`__collection__`, `collectionId = rootId`). `layout` and `hidden` describe the definition and are `400 request.invalid_field` without one. A part naming a module reserved to the server is `400 dataset.module_reserved`; no shipped module is.

**A declaring root hosts itself.** It holds its own `<rootId>.<propId>` values and the records of its own datasets with no flag and no self-membership — the marker sits in `any.type`, so the root never matches `{"any.type": "<rootId>"}` or `{"any.collections": "<rootId>"}` and member queries need no exclusion. One object is the definition, its own first user, and — filed under `miniapp` through `rootCollections` — the sidebar entry.

With a winner already registered, Ensure **adopts** it and `installed` is `false`. For a reader or guest that is a pure read, so they resolve an install they could not create; a writer's adopt also fills in declarations the root lacks (a property handle), never patching what it has. Otherwise the server creates the root with the requested type, collections and properties, registers it, and replies `installed: true`. That path is a write, so a member without write permission gets `403`; use `GET …/bundles/:bundleId` instead. Definition existence and property formats are checked *before* the root is created, so a rejected request (`400 type.not_found`, `400 collection.not_found`, `410 object.deleted`, `400 property.format_violation`) never leaves an orphan.

### The registry gate

The registry rides the space's index tree. A device that ensures before that tree has reached it would read "nothing installed" and mint a root competing with the one already out there. So every bundle call — list, get, install, uninstall, children, resolve — answers `409 bundle.not_ready` on a space whose registry has not reached this device, for every role and both root strategies (an uninstall refuses a member without write permission first):

- A space **created on this device** has its registry from the moment it is created, so its bundle calls work at once, with no network.
- A space **downloaded** to this device — a join, or a space another device of the account created — has it once its index has arrived by sync. Until then the calls answer `409 bundle.not_ready`; retry. The check is local and never waits.
- The account's own tech space always passes: an account is open only once its tech space was created here or has synced (see [Accounts](../auth/accounts.html)).

A device that holds the registry installs against its local view, offline or not, so two members who set up apart fork and resolve the loser. A winner whose tree has not reached this device is likewise `409 bundle.not_ready` — its id would reject every write.

A **1-1 space** has a rule of its own, because its index is never seeded: installing waits for the registry to converge (bounded at 30 s, cut to 3 s when no peer is connected), and when that expires a derived root installs anyway while a created root is refused.

> **Note.** `rootId` is provisional until the space syncs. Two devices that install while genuinely apart each register a root; the registry converges on one winner and the other lands in `losers`. Re-read after sync.

## Derived roots

`"derived": true` installs the bundle on the root **derived from its id**. That id is a pure function of (space, bundle id) — the derived root change carries no identity, signature or timestamp — so every device and every member computes it offline. Nothing can fork: each side registers the same id and `losers` stays empty.

This is the answer for a space's chat and the only workable one for a [one-to-one](one-to-one.html): its ACL owner is a synthetic key nobody holds, both participants are writers, and a created root leaves both refused until they converge — which never happens while apart. With a derived root each side installs immediately and the two copies merge like any other CRDT tree.

The price is permanence, in two directions:

- **No uninstall.** A derived tree cannot be deleted, so the bundle id stays bound to that root for the space's lifetime. Use it for setups that must exist on both sides of a partition, not for anything a user may remove.
- **No migration.** A bundle already installed on a created root is **adopted**, not moved: `installed: false`, `derived: false`, the created `rootId`. Moving content between roots is the client's decision.

If a created and a derived root are both claimed for one id, the derived one wins on every device and the created one becomes an ordinary loser. In a 1-1, a derived install runs the convergence wait but installs when it expires; a blind claim can therefore demote a created install this device had not seen — nothing is destroyed, but for unmergeable content such as chat the pointer moving amounts to the same thing. That is the deliberate trade that lets an offline 1-1 have a chat at all.

> **Why it matters.** A hosted chat service allocates one channel id and everyone uses it. Two encrypted peers that have never spoken cannot ask anyone for an id — but they can both compute one. Derivation replaces the allocator.

## The usecase catalog

First-party apps (`wiki`, `general-chat`, `bookmarks`, `overview`, `collections`, journal, meetings, tasks, people, CRM) ship in the server's embedded catalog under `system:<name>/v<n>` ids so every client, device, and agent converges on shared schemas. See [Catalog](catalog.html) for setup, supersedes rules, and the built-in bundle layouts.

## Children

```sh
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/bundles/notes%2Fv1/children \
  -H 'Content-Type: application/json' -d '{"seed": "settings", "type": "page", "collections": ["'$WIKI'"]}'
# → { "objectId": "bafy…" }
```

A child is a setup object derived under the bundle's current winner: `type` is required and set on first materialization, while any missing `collections` are added on every call. Seeds are permanent (≤ 256 B) and derive the same id on every device, so a restored device reaches the full install from the winner alone.

Under a created root, the child binds to the parent tree and cascade-deletes with it (`409 bundle.not_ready` if a peer's winner tree hasn't synced yet, unless the child already synced locally). Under a derived root, children bind by seed instead — same ids everywhere, and the root can never be deleted.

## Reads

```sh
curl -s http://127.0.0.1:2046/v1/spaces/$SPACE/bundles
curl -s http://127.0.0.1:2046/v1/spaces/$SPACE/bundles/notes%2Fv1     # 404 bundle.not_found
```

Rows are also readable through the ordinary dataset surface — `POST /v1/spaces/:spaceId/query` with `{"objectId": "<spaceIndexObjectId>", "dataset": "bundles"}` — which is how a client [subscribes](../realtime/subscribe.html) to live conflict updates. That path is read-only; no client can forge a claim. Raw rows carry the stored `rootId` register and no `derived` field — the derived-root verdict is applied by `GET …/bundles[/:bundleId]`, so read those when a bundle may be derived.

## Losers and resolve

`losers` is the live conflict set: claimed roots that are neither the winner nor already deleted. Non-empty means two devices installed concurrently and the loser may hold real content. Cleanup is the client's call — merge what matters out of the losing root and its children, then:

```sh
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/bundles/notes%2Fv1/resolve \
  -H 'Content-Type: application/json' -d '{"loserRootId": "bafy…"}'
# → 204
```

The server never merges; it enforces timing. A losing root arrives change by change, and a merge made from a half-arrived tree is a half-merge, so resolve is refused until the SDK reports the root fully synced and it has been observed as a loser for a five-minute grace period. The clock starts when the conflict first became visible on this device (any `GET …/bundles[/:id]` counts), not at the first resolve call. After a timing refusal the server keeps retrying in the background — in memory, dropped on restart — so clients retry too.

Key bundle errors (see [Errors](../reference/errors.html#objects-bundles-catalog) for validation codes such as `type.*`, `collection.*`, and `property.*`):

| Status | Code | When |
|--------|------|------|
| 409 | `bundle.not_ready` | the space's registry has not reached this device, or the winner's tree has not arrived |
| 409 | `bundle.loser_not_ready` | resolve: loser not fully synced or within the 5-minute grace period; uninstall: a loser's tree has not arrived (nothing deleted) |
| 409 | `bundle.not_loser` | the winner, or a root never claimed for this bundle |
| 404 | `bundle.not_found` | unknown bundle id on GET / resolve / children / uninstall |
| 409 | `object.derived_undeletable` | uninstall of a derived install — nothing is deleted |
| 409 | `bundle.reserved` | client ensure with a `system:` id (use [Catalog](catalog.html)) |
| 409 | `type.xkey_conflict` | `xKey` conflicts with an existing type/collection or a reserved catalog handle |

Resolving an already-resolved root returns 204 — the call is idempotent.

## Uninstall

`DELETE …/bundles/:bundleId` removes an install (every losing root first, then the winner) only once all of their trees exist locally, so a refusal deletes nothing:

- **Safe ordering:** Losers delete before the winner so a device observing the uninstall never finds an orphaned loser behind, and the next ensure mints a fresh root with no losers. (Deleting only the winner via `/objects` leaves live losers claimed for the next install to merge.)
- **Idempotency & timing:** Unlike `resolve`, uninstall has no grace period. Calling `DELETE` when the winner is already gone sweeps remaining losers and still returns `204`.
- **Guards:** Returns `403 space.read_only` without write access, `409 bundle.not_ready` until the registry and winner arrive, `404 bundle.not_found` if unregistered, and `409 bundle.loser_not_ready` if a loser's tree hasn't synced yet.

```sh
curl -s -X DELETE http://127.0.0.1:2046/v1/spaces/$SPACE/bundles/notes%2Fv1
# → 204
```

## Agreeing who installs

Nothing stops two members from ensuring the same bundle; the registry converges and reports a loser. To avoid the conflict entirely, either agree on one installer out of band, or ask for a `derived` root — the id both would compute anyway. Bundle records are permanent and `roots` only grows, so treat ids as a small fixed vocabulary, not a scratch namespace.

A device that logs in to an account serves nothing until the account's space list has synced, and then refuses bundle calls on each space until that space's registry has arrived. So a client ensuring right after a login adopts what the account already has instead of installing next to it. The server installs nothing and deletes nothing itself.

## Account-level bundles

Account-private data — favourites, pinned items, personal settings — lives in bundles on the account's **tech space**, whose id `GET /v1/account` returns as `techSpaceId`. Ensure, list, get, resolve and uninstall work there with two differences: the bundle must declare a definition (`parts`, `properties` or an `xKey`, type or collection), and `rootType`, `rootCollections`, `rootProperties` and children are refused. The records live on the root that declares them — a definition hosts itself — and go through `query`, `modify` and `upsert` like in any space; `DELETE /v1/spaces/:techSpaceId/bundles/:bundleId` uninstalls a created install. Everything else on the tech space answers `405 space.unsupported`.
