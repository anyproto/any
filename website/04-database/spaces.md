---
title: Spaces
description: Create, list, update and delete spaces — the encrypted, shareable containers every object lives in.
order: 10
---
# Spaces

A space is the unit of sharing and encryption: one read key, one member list, one set of objects. Everything you store belongs to exactly one space.

## Create a space

```bash
curl -X POST http://127.0.0.1:2046/v1/spaces \
  -H 'Content-Type: application/json' \
  -d '{"name": "Project Phoenix", "description": "shared notes + chat"}'
```

The body is `{name?, description?, iconCid?, spaceType?, anySpaceType?, parentSpaceId?}`. The reply is a `201` with the space's `SpaceInfo`. `spaceType` names the type of the space: `any.space`, also when empty, or `any.organization`, a space that can have [child spaces](../collaboration/child-spaces.html) and has no guest role. The type is in the space's immutable header and cannot be patched later. With `parentSpaceId` the space is created as a child of that organization, of type `any.organization.space`. Any other `spaceType` is `400 request.invalid_field`. `anySpaceType` says what the account uses the space for: a lowercase slug of at most 64 characters (`[a-z0-9][a-z0-9._-]*`, else `400 request.invalid_field`), given at create; the server writes it on the account's [derived](../collaboration/derived-spaces.html) agent space, and no route changes it afterwards. An organization and a child take it like any space: a child's is the creating account's own, and a child takes none from its organization.

```bash
any space create --name "Project Phoenix" --description "shared notes + chat"
any space create --name Acme --type any.organization
```

## The `SpaceInfo` shape

Every single-space response (`POST /v1/spaces`, `GET /v1/spaces/:spaceId`) returns the same object:

| Field | Meaning |
|-------|---------|
| `id` | The space id (base58). |
| `type` | The type in the space header, the field that tells an organization or a child space: `any.space`, `any.organization`, `any.organization.space` for a child of one, `any.onetoone` for a direct space. A filter on `any.space` matches neither an organization nor a child space. |
| `spaceType` | App-level classification: the header type for a created space, `any.onetoone` for a direct space, a tag its application chooses for a derived space. |
| `anySpaceType` | What the account uses the space for, such as `bao` for its agent space. The account's own: synced across its devices with the space list, readable before the space loads, never visible to other members. Omitted on a space the account gave no use. |
| `author` | The owner's account identity, from the ACL (omitted until this device has loaded the space). |
| `name`, `description`, `iconCid` | Member-replicated metadata. |
| `status` | `active`, `deleted`, `joining`, `one_to_one_pending`, `one_to_one_declined`, `invite_pending`, `invite_declined`, `guest_revoked`. |
| `ownRole` | Your role: `owner` / `admin` / `writer` / `reader` / `guest` / `none`. `none` also means "not mirrored yet" — `GET …/members/me` is the authoritative read. |
| `createdAt` | RFC 3339 added-to-account time (create for the author, join for a joiner). The zero time means unknown. |
| `spaceIndexObjectId` | The deterministic id of the in-space object that owns the metadata — subscribe to it for live name/icon updates. |
| `settings` | Your account-private per-space settings; `anySpaceType` is never among them (omitted when it holds no key). |
| `derived` | `true` for permanent account-derived spaces (see [Derived spaces](../collaboration/derived-spaces.html)). |
| `parentSpaceId` | The parent of a child space; omitted on a top-level space (see [Child spaces](../collaboration/child-spaces.html)). |
| `refusal` | What the coordinator refused for the space: `parent_not_available`, `parent_deleted`, `parent_invalid`, `parent_permission_denied`, `child_limit_reached`, `space_limit_reached` on a child the network did not accept, `has_children` on a deleted space whose deletion waits for its children. Omitted when nothing is refused. |
| `push` | Push key material `{spaceKey, encKey, encKeyId}` (see [Push](../notifications/push.html)). |

## List spaces

```bash
curl http://127.0.0.1:2046/v1/spaces               # active spaces only
curl 'http://127.0.0.1:2046/v1/spaces?status=all'  # every row, tombstones included
curl 'http://127.0.0.1:2046/v1/spaces?status=invite_pending'
```

`GET /v1/spaces` returns the mapped `SpaceInfo` rows and hides non-active spaces by default. Pending invites, incoming direct spaces and deleted tombstones are the same list filtered on `status`.

For a filterable, sortable or live view use the query primitive over the raw space rows — `POST /v1/spaces/query` and `POST /v1/spaces/query/subscribe` take the standard [query body](reading-data.html). Rows there carry `createdAt` as an instant, so `{"sort": ["-createdAt", "-id"]}` is newest-first. See [Space list](../realtime/space-list.html).

```bash
any space query --sort -createdAt,-id --limit 10
any space subscribe
```

## The account's agent space

The account's agent space is the space whose row carries `anySpaceType: "bao"`. Find it in the space list: the active row with that value. With more than one, a regular space comes before a derived one (`derived: true`), and among regular spaces the earliest `createdAt` wins (the lower `id` on a tie). Apply the rule to the list as it changes: the choice moves when a row that comes first arrives.

```bash
curl -s http://127.0.0.1:2046/v1/spaces | jq '[.spaces[] | select(.anySpaceType == "bao")]'
```

With no such row the account has no agent space. Create it:

```bash
curl -X POST http://127.0.0.1:2046/v1/spaces \
  -H 'Content-Type: application/json' \
  -d '{"name": "Bao", "anySpaceType": "bao"}'
```

The create needs no network, and the space's [bundles](../collaboration/bundles.html) work at once. Creating it is an explicit act: the create-account flow, or a user's "set up" action on an account that has none, never a boot step. A device that logged in has synced the space list once, so a list without such a row means no device had set one up by then, or the server is about to mark the account's derived space (below). On a later start the list is what the device held when it stopped: the account opens without waiting for the network, and a row another device created meanwhile arrives with the tech space's next sync. Offer the create only while the list has no such row and the tech space has completed its initial read (`state: "synced"` on `GET /v1/spaces/<techSpaceId>/sync-status`, with `techSpaceId` from `GET /v1/account` — or, on an ungranted account where `state: "plan_required"` appears as soon as a peer connects, before pulling, and never reaches `"synced"`, only after waiting for a pull attempt via `POST /v1/spaces/<techSpaceId>/sync` (`204`) or a non-zero `lastSyncedAt`; both are best-effort readiness hints rather than strict proof the full list arrived if peers failed or updates are still queued, never merely on entering `"plan_required"`), and keep watching the list: a row from a device that was offline (or had not pushed without a sync plan) can still arrive.

An account that set up its agent space as a [derived space](../collaboration/derived-spaces.html) keeps it. The server writes `anySpaceType: "bao"` on that space's row shortly after the account starts or the row arrives, so a list read at that moment can show the row without the value. While the device holds that space the create answers `409 space.derived_exists` and creates nothing; `details.spaceId` names the space.

## Read one space

```bash
curl http://127.0.0.1:2046/v1/spaces/$SPACE
any space get $SPACE
```

`GET /v1/spaces` answers from the account's index alone and loads no space. `GET /v1/spaces/:spaceId` materialises an active space. A pending or deleted row is served straight from the account's index — plain row info, no `spaceIndexObjectId`, nothing downloaded. That is deliberate: reading a pending invite must not pull the space's content before you accept it.

## Update metadata

```bash
curl -X PATCH http://127.0.0.1:2046/v1/spaces/$SPACE \
  -H 'Content-Type: application/json' \
  -d '{"name": "Phoenix", "description": ""}'
any space update $SPACE --name Phoenix --description ""
```

`PATCH /v1/spaces/:spaceId` takes `{name?, description?, iconCid?}` and returns `204`. A key absent from the body leaves the field alone; a key present with `""` clears it. At least one key is required (`400 request.missing_field`). A member without write permission gets `403 space.read_only`; so does a removed one until its row turns `deleted`, then `409 space.deleted`.

The write lands in the space and replicates to every member. Each peer mirrors the converged value back into its own space list asynchronously, so an immediate re-`GET` can briefly return the old name. Attach a subscription filtered on `spaceIndexObjectId` when you need the converged state.

## Account-private settings

Settings are yours alone: they sync across your own devices and are invisible to other members.

```bash
curl -X PATCH http://127.0.0.1:2046/v1/spaces/$SPACE/settings \
  -H 'Content-Type: application/json' \
  -d '{"set": {"notifyMode": "mentions"}, "unset": ["oldKey"]}'
any space settings $SPACE --set notifyMode=mentions
```

Keys are single-level strings other than `anySpaceType`, values are scalars (string, number, bool). Read them back from `SpaceInfo.settings`. Works on any row the account knows — including a pending direct space you want to mute before accepting.

> **Note.** Metadata (`PATCH /v1/spaces/:spaceId`) is member-visible; settings (`PATCH …/settings`) are account-private. They are separate endpoints on purpose so a write never lands in the wrong audience.

## Sync now

```bash
curl -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/sync   # → 204
any space sync $SPACE
```

Forces an immediate head-sync round against the network instead of waiting for the periodic timer, and blocks until it completes. For a plan-gated space (where sync-write grants currently disallow pushing), the round is pull-only against hosted sync nodes (direct LAN/P2P peers still sync both ways) and also triggers an asynchronous sync-receipt refresh (debounced to at most once per minute). Normal operation never needs it; use it for a "sync now" button or to collapse convergence waits in tests. Ongoing state lives at [Sync status](../realtime/sync-status.html).

## Delete a space

```bash
curl -X DELETE http://127.0.0.1:2046/v1/spaces/$SPACE   # → 204
any space delete $SPACE --yes
```

Deletion is offline-first. The local half is the same for every space: a synced `deleted` tombstone is written and all local storage for the space is dropped (disk reclaimed even offline). The network half, the signed delete, is the owner's; a member deleting a space they joined offloads it locally. One delete needs the network: that of an organization the account owns, or whose owner this device does not know. Its signed delete is sent on the call path, the call waits for the coordinator at most five seconds, and without an answer that settles the delete it is `503 network.unreachable`: nothing is written on this device, and the deletion can be pending on the network; repeat the call, and read the next answer as [child spaces](../collaboration/child-spaces.html#deleting) says. A background reconciler sends the delete of any other space the account owns.

The row stays in the account's list with `status: "deleted"` as a tombstone, which is why the default list filters to active. A space another account owns leaves that state when you [join it again](../collaboration/invites.html#join-again). `GET /v1/spaces/:spaceId` on it still answers `200` with that status, while every write and space-scoped read is `409 space.deleted` — branch on `status`, not on the status code. Derived spaces refuse deletion with `409 space.derived_undeletable`; an unknown id is `404 space.not_found`. An organization that still has [child spaces](../collaboration/child-spaces.html#deleting), the ones in deletion included, answers `409 space.has_children` and nothing is changed: delete the children, then the organization once `GET /v1/spaces/:spaceId/children` lists none, and remove a child the refusal names in `details.childSpaceId`. On a `joining` row the call withdraws the join request instead: the row reads `deleted` and stays re-joinable.

## Related

- [Members and roles](../collaboration/members-and-roles.html), [Invites](../collaboration/invites.html) — sharing a space.
- [One-to-one](../collaboration/one-to-one.html) — direct spaces derived from two identities.
- [Child spaces](../collaboration/child-spaces.html) — organizations and the spaces created under them.
- [Derived spaces](../collaboration/derived-spaces.html) — well-known per-account spaces.
