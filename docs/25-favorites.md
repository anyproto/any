# Favourites — the account-level bundle (client contract)

Cross-space favourites: a tree of starred objects and folders, private
to the account, synced across its devices, ordered. Favourites is a
CLIENT-REGISTERED bundle — this document is the contract every client
ships verbatim (the declaration below is canonical; identical requests
converge). No favourites code exists on the server.

## Model

One bundle, `favorites/v1`, on the **tech space** (`techSpaceId` from
`GET /v1/account`), installed on a CREATED root — deletable, forking
on concurrent offline installs (see § Forks). One part, `entries`, with
one records dataset of the same key — its storage collection is the
namespaced **`<rootId>_entries`** (`03-api.md` § Parts and modules), the
`dataset` value in every read and write below; read it off the parts
list rather than composing it. One record per entry, the record id
deterministic from what the entry IS —

| entry | record id |
|---|---|
| starred object | its canonical link: `any://o/<spaceId>/<objectId>` (a record link `any://o/<s>/<o>/<dataset>/<recordId>` is also valid) |
| folder | `f:` + a client-minted token (`[A-Za-z0-9_-]{1,64}`) |

so two devices starring the same object write the *same* record, star
is an idempotent upsert, and "is this starred" is a point lookup. The
id prefix is the kind discriminator — there is no `type` field.

Fields (schema is discoverable: `GET /v1/spaces/<tech>/types/<rootId>/parts`,
each dataset carrying its storage collection in `collection`):

| field | | |
|---|---|---|
| `parentId` | required | `""` = top level, else a folder's record id |
| `pos` | required | lexid; orders siblings (allocator: `CharsAllNoEscape`, block 4, step 100) |
| `removed` | | `true` = soft-deleted; absent/false = live |
| `name` | | folder name \| mirrored target `any.name` |
| `iconCid` | | mirrored target `any.icon` (folders: optional) |
| `type` | | mirrored target `any.type` (type-default icon fallback) |
| `creator`, `createdAt`, `modifiedAt` | stamped | server-derived; client writes rejected |

Undeclared keys are permitted (`dynamic`) — a newer client's field is
not dropped by an older peer.

## Install and adopt

Startup is a locked read, never an ensure:

```
GET /v1/spaces/<techSpaceId>/bundles     → { "bundles": […], "synced": true }
```

The tech space's registry is always one to trust: an account is open
only once its tech space was created on this device or has synced
(`03-api.md` § Auth). So no `favorites/v1` row = not installed, as far
as this device has synced; a device that was apart can still learn of
an install made elsewhere, which is what the fork handling below is
for. When the row exists, take `rootId` — it is the `objectId` for
everything below.

Ensure on FIRST WRITE (the user's first star on a device that has no
row), with the canonical request:

```
POST /v1/spaces/<techSpaceId>/bundles
{ "id": "favorites/v1", "name": "Favorites", "hidden": true,
  "parts": [{ "key": "entries", "datasets": [{
    "key": "entries", "idRule": "user", "dynamic": true,
    "idPattern": "^(any://o/.+|f:[A-Za-z0-9_-]{1,64})$", "idMaxLen": 256,
    "fields": [
      {"key": "parentId", "kind": "string", "required": true, "mutableBy": "any"},
      {"key": "pos", "kind": "string", "required": true, "mutableBy": "any"},
      {"key": "removed", "kind": "boolean", "mutableBy": "any"},
      {"key": "name", "kind": "string", "mutableBy": "any"},
      {"key": "iconCid", "kind": "string", "mutableBy": "any"},
      {"key": "type", "kind": "string", "mutableBy": "any"},
      {"key": "creator", "stamp": "creator"},
      {"key": "createdAt", "stamp": "createTime"},
      {"key": "modifiedAt", "stamp": "modifyTime"}
    ] }] }] }
```

Idempotent — the first call installs, later calls adopt. The root
DECLARES the type, and a declaring root hosts its own records, so the
entries live on it — no flag, no self-membership, in any space
(`03-api.md` § Bundles). Uninstall = `DELETE
/v1/spaces/<tech>/bundles/<id>`; the id then reads as not installed
and a later install mints a fresh root.

### Forks

Two devices ensuring while apart (each starred something before first
sync) install two roots; the registry converges on one winner, the
other lands in the bundle's `losers`. The client that observes a loser
merges its `entries` into the winner — upsert each live record through
this schema (link ids merge into the same record; folders re-mint) —
then calls `POST …/bundles/favorites%2Fv1/resolve` with
`{"loserRootId": "<loser root>"}`. Ensuring lazily (first write, not
startup) is what keeps this rare.

## Writes

Star (idempotent — re-running re-places and un-removes):

```
POST /v1/spaces/<tech>/upsert
{ "objectId": "<root>", "dataset": "<rootId>_entries", "records": [
  { "id": "any://o/<spaceId>/<objectId>",
    "fields": { "parentId": "", "pos": "<lexid>",
                "name": "<target any.name>", "iconCid": "<target any.icon>",
                "type": "<target any.type>", "removed": false } } ] }
```

Folder:

```
{ "id": "f:<token>", "fields": { "parentId": "", "pos": "<lexid>", "name": "Work" } }
```

Un-star / delete a folder — **soft, always**:

```
POST /v1/spaces/<tech>/modify
{ "objectId": "<root>", "dataset": "<rootId>_entries", "records": [
  { "id": "any://o/…", "ops": [ { "type": "$set", "path": "removed", "value": true } ] } ] }
```

Deleting a folder also sets `removed: true` on every entry under it,
subfolders included, in the same `modify`.

Never hard-delete (`delete-records`): CRDT tombstones are sticky, so a
deleted id can never be created again — the link would be un-star-able
forever. Move / reorder / rename are `$set` of `parentId` / `pos` /
`name` through the same `modify` shape.

## Reading and rendering

The tree is read a level at a time, each level a window that grows to
load more. An expanded folder's level:

```
POST /v1/spaces/<tech>/query/subscribe
{ "objectId": "<root>", "dataset": "<rootId>_entries",
  "filter": { "parentId": "<folderId>", "removed": { "$ne": true } },
  "sort": ["pos", "id"], "limit": 50 }
```

Every live folder, for § Tree semantics:

```
{ "objectId": "<root>", "dataset": "<rootId>_entries",
  "filter": { "id": { "$gte": "f:", "$lt": "f;" }, "removed": { "$ne": true } },
  "sort": ["id"], "limit": 1000 }
```

The top level holds every entry whose `parentId` names no live folder:

```
{ "objectId": "<root>", "dataset": "<rootId>_entries",
  "filter": { "parentId": { "$nin": ["<every live folder id>"] },
              "removed": { "$ne": true } },
  "sort": ["pos", "id"], "limit": 50 }
```

Rebuild it when the live folder set changes. Folders on a `parentId`
cycle render at the top level, merged by `pos`, then `id`, and leave
their parent's window.

Render **from the entries alone**: the mirrored `name` / `iconCid` /
`type` make every entry displayable instantly — offline, and on a
device that never loaded the target's space. Layer freshness on top
with **batched target subscriptions**:

### Target subscriptions, in batches

Group the held entries' links by `spaceId` (the id prefix) and open ONE
stream per space they point into:

```
POST /v1/spaces/<spaceId>/objects/query/subscribe
{ "filter": { "id": { "$in": [ "<objectId1>", "<objectId2>", … ] } },
  "sort": ["id"], "limit": <number of ids> }
```

- `limit` = the batch size: the window must hold every id, or targets
  past the window read as absent.
- Skip spaces whose row is not loaded on this device (`localStatus`
  from the space-list stream below) — the subscribe would fail; those
  targets render from the mirror as unavailable-fresh.
- **When the batch changes** (star/un-star adds or drops an id in that
  space), close the stream and reconnect with the new `$in` list —
  the windowed contract's recovery rule; there is no in-place filter
  update.
- Interpret deltas: `added`/`updated` rows carry the live `any.name` /
  `any.icon` / `any.type` → refresh the mirror **only when a value
  differs** (after the first device writes, the others see the updated
  entry and skip — no ping-pong). A `removed` entry is definitive ONLY
  with `reason: "deleted"`; `filtered-out` / `displaced` mean the
  object still exists.
- An id absent from the initial snapshot proves nothing (an object
  tombstoned before this device subscribed never enters a window) —
  it is *unavailable*, not deleted. `GET /v1/spaces/<s>/objects/<o>`
  answers `410 object.deleted` when a definitive single check is
  needed.

Plus one account-wide `POST /v1/spaces/query/subscribe` for those
spaces' raw rows, `{"id": {"$in": [<spaceIds>]}}` sorted `["id"]`, `limit`
the number of spaces — `name` / `icon` / `remoteStatus` / `localStatus` —
which feeds both the "… in <Space>" labels and the space-gone cleanup
signal. Reconnect it when that set of spaces changes.

Target state, derived from those subscriptions:

| observation | state |
|---|---|
| row present | live |
| `removed { reason: "deleted" }` delta | deleted — definitive |
| space row `remoteStatus: "deleted"` | space gone — definitive |
| space not loaded here / row absent from the snapshot | **unavailable — NOT deleted** |

## Cleanup

A dangling entry costs nothing — rendering is a join; hide or badge it.
Rules:

- On a **definitive** signal only, a client may `$set removed: true`.
- On not-found / unavailable: do nothing. A fresh device or an unloaded
  space looks exactly like a deleted target.

## Tree semantics — client policy, not server rules

Every device must compute the same view from the same records:
resolution is read-side and deterministic, and no client repairs state
with writes. The policy:

- an entry whose folder is `removed` (one that synced in after the
  delete) — render at top level;
- cycles from concurrent moves (A: F1→F2, B: F2→F1) — render the cycle
  members at top level;
- a `parentId` with no folder record — render at top level, never hide;
- "is starred" — the object has a live entry, wherever it renders.

## See also

- `03-api.md` § Bundles → Tech-space bundles
- `08-clients.md` § 12 (account-level bundles recipe)
- `09-query.md` (filters, sort, paging), `04-subscriptions.md` (subscribe frames)
