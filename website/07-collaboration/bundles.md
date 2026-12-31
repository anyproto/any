---
title: Bundles
description: Register what a space has installed — one root per bundle, adopted or installed, optionally derived so it can never fork — and resolve the losers when two devices installed apart.
order: 60
---
# Bundles

A bundle is one thing installed into a space — a chat, an app's setup, a marketplace package — registered as one root object under a permanent id, with every setup object derived from that root. One converged id names the whole install, so every member and device reads and writes the same objects instead of each creating their own.

## Why a registry

Clients that each `create a chat object if none exists` leave a space with two or three parallel chats, most visibly in a one-to-one. The registry (the `bundles` dataset on the space's index object) is the convergence point: when two devices install concurrently it converges on one deterministic winner and lists the rest as losers. Clients register their own bundles; the server enforces the timing of deleting a losing root, and owns one id namespace — ids under `system:` are installed only through its embedded [catalog](#the-usecase-catalog) (`409 bundle.reserved` on a client ensure).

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

```bash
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
| `parts` | parts of the root type (`typeId = rootId`) — the [modules](../types/index.html) and records datasets (`<rootId>_<key>`) objects of that type hold; ≤32; the same draft shape as `POST …/types/:typeId/parts`. Refused with `collection` |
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

The well-known apps that ship with the product — the wiki, the Collections app (the `collections` usecase: browse and manage objects by type), journal, meetings, tasks, bookmarks, people, CRM, the general chat, the space's Overview, the wiki's Library rows — are bundles in a catalog embedded in the server, under `system:<name>/v<n>` ids. A **usecase** is a set of those bundles plus the usecases it `requires`. The catalog declares every type, collection, property and dataset its apps use, so each client, device and agent that sets a usecase up resolves the same ids instead of minting its own.

Each catalog bundle declares a `type` (parts, layout, columns) **or** a `collection` (columns only), never both. A type is a format — it brings a layout or a part of its own — so `profile`, `task`, `bookmark`, `meeting` and the general chat are types, and everything that only adds columns is a collection: the wiki, the journal, `person`, `organization`, `deal`, `project`, `area`, `bookmark_folder`, and the seven role facets `contact`, `investor`, `customer`, `partner`, `vendor`, `cofounder` and `candidate`. A contact is a `profile` filed under `person` and under `contact`, with each collection's values in its own namespace; a deal, a project, a bookmark folder and a journal entry are pages. A collection names the type of its rows in `meta.defaultType`.

A bundle may **supersede** another of its usecase: a space that has the superseded bundle installed keeps it and never receives the one that supersedes it, and every other space receives the new one only. That is how a definition changes kind without touching a space that already uses it — `system:person/v1` (a type) stays where it is, and a space set up later gets `system:person/v2` (a collection) and `system:profile/v1`. Bundles linked by `supersedes` are decided together, so a space stays on the old shape while it has any of them, and the catalog listing marks an old bundle `superseded: true`. Read which one a space has from the setup reply: it names `typeId` or `collectionId`.

```
GET  /v1/catalog                    → 200 { usecases: [...] }
GET  /v1/catalog/:usecaseId         → 200 usecase             404 catalog.not_found
POST /v1/catalog/:usecaseId/setup   → 200 { usecase, bundles: [...] }      body { spaceId }
```

Every usecase that installs an app carries a `guide`: markdown, at most 4000 characters, written for an agent that helps a person use the app or works with its data. It describes the app's screens and flows and says what the properties mean in use. Read it before writing into an app you did not build.

Setup walks the dependency closure (dependencies first) against one pass of the registry gate and runs Ensure's adopt-or-install per bundle; it is idempotent, and a failure names the step in `details.bundleId` while the steps before it stand, so the next call resumes. Each reply entry carries the registry row (`bundle`), `installed`, and — for a bundle that declares a definition — `typeId` or `collectionId` (the root id, whichever kind it declares) plus `properties` (xKey → property id). An install whose `xKey` a type or collection in the space already holds is `409 type.xkey_conflict` with `details.existingTypeId` or `details.existingCollectionId`; its message names the rename that frees the handle (`POST …/properties/<id>/set/type`, or `…/set/collection`, with `{"patch":{"xkey":"<new handle>"}}`). Type and collection create, a client bundle install or adopt and a handle change all refuse a catalog handle, so a user definition never takes one that way. Which usecases a space has reads off `GET …/bundles`. CLI: `any catalog list | get | setup`.

### Bookmarks

```bash
any catalog setup bookmarks "$SPACE"
```

Setup installs `system:bookmark-folder/v1`, `system:bookmark/v1` and `system:bookmarks/v1`. A bookmark is an object of the `bookmark` type (the bundle's `typeId`), with the `bookmark` layout, an editor body for the reader's notes and a chat part for its discussion, carrying the URL, the one folder it sits in, an archived flag and its place in the folder's order in that type's namespace. A bookmark with no folder that is not archived is in the Inbox. List bookmarks with `{"any.type": "<bookmarkTypeId>"}`.

Folders are pages filed under the `bookmark_folder` collection: a `parent` relation puts one folder inside another, and `position` orders folders among their siblings. The app root is a `page` filed under the built-in `miniapp` collection, with `miniapp.bundle` set to `system:bookmarks/v1`.

### The general chat

The catalog's `general-chat` usecase installs the space's well-known chat, a derived root every device computes (any type or bundle may declare a chat part of its own):

```bash
curl -s -X POST http://127.0.0.1:2046/v1/catalog/general-chat/setup \
  -H 'Content-Type: application/json' -d '{"spaceId": "'$SPACE'"}'
```

Use the entry's `bundle.rootId` as the [chat](../types/chat.html) object. Every client that runs the setup lands on the same root, on both sides of a 1-1 too, and no other object may carry its type.

### The Overview

The `overview` usecase holds the space's shared Overview: its widgets and sections, their order, what it opens with and where the space opens to. Writers arrange it and every member sees the same thing. A writer sets it up on the first change; a reader only reads the registry, and no bundle means the client's defaults:

```bash
any catalog setup overview "$SPACE"     # writer, on the first change
curl -s http://127.0.0.1:2046/v1/spaces/$SPACE/bundles/system%3Aoverview%2Fv1   # reader
```

The creating client sets it up with the wiki and the chat, so every joiner adopts one root; two writers who set it up while apart merge the loser's records into the winner where the winner has none, and resolve it. It hosts one records dataset, `<rootId>_entries`, with one record per entry, and the record id says what the entry is: `settings`, `w:chat` or `w:object:<objectId>` for a widget, `s:bin` for a section, `f:<token>` for a folder of collections, `t:<collectionId>` for a collection's place. Entries are ordered by a lexid `pos`, then by record id, removed with `removed: true` (record deletes are refused: `409 dataset.undeletable`), and read live with one subscribe on the root. A reader's write is `403 space.read_only`. The full contract is the server's `docs/28-well-known-bundles.md`.

> **Why it matters.** A space's layout is shared state with no server to own it. One record per entry lets two editors who rearrange the same Overview offline merge field by field instead of one overwriting the other's list.

## Children

```bash
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/bundles/notes%2Fv1/children \
  -H 'Content-Type: application/json' -d '{"seed": "settings", "type": "page", "collections": ["'$WIKI'"]}'
# → { "objectId": "bafy…" }
```

A child is a setup object derived under the bundle's current winner: `type` is required and set on first materialization, `collections` the child lacks are added on every call. It is deterministic per (space, root, seed), materialized on the first call, the same id on every device — a restored device reaches the whole install from the winner alone. Seeds are permanent and ≤256 B. Under a created root the child binds to the parent's tree and cascade-deletes with it; on a member whose copy of the winner has not landed, the call is `409 bundle.not_ready`, unless the child itself has already synced (then its id comes back). Under a derived root the child binds by seed instead — same ids everywhere, and the cascade is moot on a root that can never be deleted.

## Reads

```bash
curl -s http://127.0.0.1:2046/v1/spaces/$SPACE/bundles
curl -s http://127.0.0.1:2046/v1/spaces/$SPACE/bundles/notes%2Fv1     # 404 bundle.not_found
```

Rows are also readable through the ordinary dataset surface — `POST /v1/spaces/:spaceId/query` with `{"objectId": "<spaceIndexObjectId>", "dataset": "bundles"}` — which is how a client [subscribes](../realtime/subscribe.html) to live conflict updates. That path is read-only; no client can forge a claim. Raw rows carry the stored `rootId` register and no `derived` field — the derived-root verdict is applied by `GET …/bundles[/:bundleId]`, so read those when a bundle may be derived.

## Losers and resolve

`losers` is the live conflict set: claimed roots that are neither the winner nor already deleted. Non-empty means two devices installed concurrently and the loser may hold real content. Cleanup is the client's call — merge what matters out of the losing root and its children, then:

```bash
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/bundles/notes%2Fv1/resolve \
  -H 'Content-Type: application/json' -d '{"loserRootId": "bafy…"}'
# → 204
```

The server never merges; it enforces timing. A losing root arrives change by change, and a merge made from a half-arrived tree is a half-merge, so resolve is refused until the SDK reports the root fully synced and it has been observed as a loser for a five-minute grace period. The clock starts when the conflict first became visible on this device (any `GET …/bundles[/:id]` counts), not at the first resolve call. After a timing refusal the server keeps retrying in the background — in memory, dropped on restart — so clients retry too.

| Status | Code | When |
|--------|------|------|
| 409 | `bundle.not_ready` | the space's registry has not reached this device, or the winner's tree has not arrived |
| 409 | `bundle.loser_not_ready` | resolve: loser not fully synced, or within the grace period; uninstall: a loser's tree has not arrived, nothing deleted — retry |
| 409 | `bundle.not_loser` | the winner, or a root never claimed for this bundle |
| 404 | `bundle.not_found` | unknown bundle id on GET / resolve / children / uninstall |
| 409 | `object.derived_undeletable` | uninstall of a derived install — nothing is deleted |
| 409 | `bundle.reserved` | a client ensure with a `system:` id |
| 403 | `token.forbidden` | a [key](../operations/security-model.html#keys-for-outside-tools) that installs, changes or removes a bundle under `app:` that is not its own app's |
| 409 | `type.xkey_conflict` | an install whose `xKey` another type or collection in the space already holds (`details.existingTypeId` / `details.existingCollectionId`), or a client install or adopt taking a handle the usecase catalog declares (`details.catalogBundleId`, `details.usecase`) |
| 400 | `dataset.module_reserved` | a part naming a module reserved to the server |
| 400 | `request.missing_field` | a bundle that declares nothing and has no `rootType` |
| 400 | `type.not_found` | `rootType` does not exist in the space |
| 400 | `type.not_a_type` | `rootType` names a collection — a collection goes in `rootCollections` |
| 400 | `type.reserved_carrier` | `rootType` names a type only its own root may carry (one declaring a reserved module) |
| 400 | `collection.not_found` | a `rootCollections` entry or a `rootProperties` owner does not exist in the space |
| 400 | `collection.not_a_collection` | a `rootCollections` entry names a type, or a `rootProperties` owner is a type other than `rootType` |
| 400 | `property.format_violation` | a `rootProperties` value does not fit its property's descriptor |
| 410 | `object.deleted` | `rootType`, a `rootCollections` entry or a `rootProperties` owner was deleted |

Resolving an already-resolved root returns 204 — the call is idempotent.

## Uninstall

`DELETE …/bundles/:bundleId` deletes the install: every losing root, then the winner, and only once every one of them is on this device, so a refusal deletes nothing. The claim set is add-only, so deleting the winner object alone also reads as uninstalled but leaves its live losers claimed, and the next install inherits them as losers for a client's fork merge to bring back. Losers go first, so a device that sees the bundle as uninstalled never finds a loser left behind, and the next ensure mints a fresh root with no losers. Idempotent: 204 for a bundle whose winner is already gone, with its losers swept, so call it without a `GET` first: a row whose winner died through the object route reads 404 on `GET` and 204 here. An uninstall discards, so unlike resolve it has no grace. A member without write permission gets `403 space.read_only`; then the registry gate: `409 bundle.not_ready` until the space's registry has reached this device; a bundle the registry does not list is `404 bundle.not_found`. While a loser's tree has not reached this device the call is `409 bundle.loser_not_ready`; while the winner's has not, `409 bundle.not_ready`; retry either.

```bash
curl -s -X DELETE http://127.0.0.1:2046/v1/spaces/$SPACE/bundles/notes%2Fv1
# → 204
```

## Agreeing who installs

Nothing stops two members from ensuring the same bundle; the registry converges and reports a loser. To avoid the conflict entirely, either agree on one installer out of band, or ask for a `derived` root — the id both would compute anyway. Bundle records are permanent and `roots` only grows, so treat ids as a small fixed vocabulary, not a scratch namespace.

A device that logs in to an account serves nothing until the account's space list has synced, and then refuses bundle calls on each space until that space's registry has arrived. So a client ensuring right after a login adopts what the account already has instead of installing next to it. The server installs nothing and deletes nothing itself.

## Account-level bundles

Account-private data — favourites, pinned items, personal settings — lives in bundles on the account's **tech space**, whose id `GET /v1/account` returns as `techSpaceId`. Ensure, list, get, resolve and uninstall work there with two differences: the bundle must declare a definition (`parts`, `properties` or an `xKey`, type or collection), and `rootType`, `rootCollections`, `rootProperties` and children are refused. The records live on the root that declares them — a definition hosts itself — and go through `query`, `modify` and `upsert` like in any space; `DELETE /v1/spaces/:techSpaceId/bundles/:bundleId` uninstalls a created install. Everything else on the tech space answers `405 space.unsupported`.
