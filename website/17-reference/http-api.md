---
title: HTTP API
description: Every endpoint of the any server, grouped as the server registers them, with bodies, return shapes and the error codes each one can answer.
order: 10
---
# HTTP API

The `any` server listens on `127.0.0.1:2046` and exposes one JSON API under `/v1/`. Endpoints map onto one SDK call each — the consumer-side features built next to the SDK (search, links and backlinks, the event bus, processes, the local store) are marked — reads always go through `/query`, and every dataset write returns the same result shape.

## Conventions

- **Base path** `/v1/`. Media type `application/json; charset=utf-8` for every request with a body and every response, except the raw routes: file attach and content carry file bytes, the avatar upload takes the image, local-store export returns `application/gzip` and import takes that file as its body, and every `…/subscribe` answers `text/event-stream`. A `POST`, `PUT`, `PATCH` or `DELETE` body with a missing or different `Content-Type` answers `415 request.unsupported_media_type`; a request without a body needs no header.
- **Status codes**: `200` reads, `201` creates, `204` side-effect-only endpoints. Errors always use the envelope in [Errors](errors.html).
- **Ids in paths** are URL-safe strings; segments are URL-encoded (a bundle id like `favorites/v1` becomes `favorites%2Fv1`).
- **Object ids**: wherever a request names an object (the `:objectId` path param, the top-level body `objectId`, `?objectId=` on the file list) the value is the full id (59 characters, used as is) or a short id, the head of the id: an optional `bafyrei`, then 5 to 52 of the characters that follow it (`[a-z2-7]`). Anything else is `400 request.invalid_field`; a serialized nil is `400 object.id_required`. A short id no object carries is `404 object.not_found` on every route; one that several share is `409 object.ambiguous_id`. Every other id is a full id. See [Short ids](../database/objects.html#short-ids).
- **Body limit** 1 MB on every route except file attach, the avatar upload and local-store import, whose raw bodies stream past it.
- **Strict bodies**: endpoints whose OpenAPI schema carries `additionalProperties: false` answer `400 request.unknown_field` for any unknown top-level key. `GET /v1/openapi.json` is the authoritative list.
- **Unauthorized server**: until an account is booted, every route except `/v1/health`, `/v1/shutdown`, `/v1/openapi.json`, `/v1/auth`, `/v1/auth/derive`, `/v1/auth/pair*`, `/v1/tokens` and `/v1/local-discovery` answers `401 auth.required`.
- **Tokens**: send `Authorization: Bearer <token>`. It is optional unless the server requires tokens, and a wrong one is always refused: `401 token.invalid`, or `401 auth.required` while no account is open ([Security model](../operations/security-model.html#the-socket-loopback-and-tokens)). Three `GET` routes take `?sig=` instead, for an `<img>` or a `<video>` ([file links](../operations/security-model.html#file-links)).
- **Tech space**: `GET /v1/account` returns its id as `techSpaceId`. It is a valid `:spaceId` for bundles, for types, collections and records on bundle roots, and for the space read, sync-status, debug and sync routes; every other space-scoped route there answers `405 space.unsupported`.

### Write result

Every dataset write — `/modify`, `/delete-records`, and the chat and editor handlers — returns `api.ModifyResult`:

```json
{ "versionId": "<change VersionId>", "changeId": "<changeId>",
  "recordIds": ["<id>"], "rejections": [] }
```

`recordIds` mirrors the input order (`recordIds[0]` is the server-derived id on a create; on a shared dataset each is `<objectId>/<recordId>`); `rejections` appears only when a handler dropped an op or record (`versionId` and `changeId` are `""` when every record was refused because it does not exist here and no change was written; `changeId` is also `""` on local-scope writes). Writes never return the record body — read it back through `/query` or live through `/query/subscribe` (see [Reading data](../database/reading-data.html)).

## Meta

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| GET | `/v1/health` | — | `{status, version, networkId, account, bootstrapping, crdtVersion?, tokensRequired}` | works unauthorized (`account: ""`); with tokens required, a call without a token gets `{status, version, tokensRequired}` only; `networkId` is the joined any-sync network, set from startup; `bootstrapping` is true while the background catch-up pass runs; `crdtVersion {supported, stored, newer}` — `newer` means the account was written by a newer release and this server is read-only |
| POST | `/v1/shutdown` | header `X-Any-Control-Token` | 204 | managed servers only (`403 shutdown.not_managed` on standalone; `403 control.forbidden` without the token); drains in-flight streams for up to 10 s |
| POST | `/v1/tokens` | `{name, tiedToAccount?}` (+ header `X-Any-Control-Token` on managed) | 201 `{token}` | the server's owner only (`403 token.forbidden` for an app token); a full-access token, shown once, gone when the server stops; `tiedToAccount` ends it on logout and account switch too, and needs an open account ([Security model](../operations/security-model.html#the-socket-loopback-and-tokens)) |
| GET | `/v1/keys` | — (+ header `X-Any-Control-Token` on managed, as on the three below) | `{keys: [{id, name, app?, spaces?, allSpaces?, fullAccess?, createdAt, lastUsedAt?}]}` | the server's owner only |
| POST | `/v1/keys` | `{name, app?, spaces?: [{spaceId, access}], allSpaces?, fullAccess?}`; `access` and `allSpaces` are `read` or `write` | 201 `{key, id, …}` | a lasting key for an outside tool; `key` is shown once; `404 space.not_found` for what is no active space of the account ([Keys](../operations/security-model.html#keys-for-outside-tools)) |
| PUT | `/v1/keys/:id` | as on POST, without `app` | the key's record | replaces the name and all the access, and ends the key's open streams; `404 key.not_found` |
| DELETE | `/v1/keys/:id` | — | 204 | revokes the key at once; `404 key.not_found` |
| GET | `/v1/keys/me` | — | the caller's record, with `wanted` when its tool has asked for spaces, or `{fullAccess: true}` for an app token | any token |
| POST | `/v1/key-requests` | `{app, name, wanted?: [{bundle, title, access}]}` | 201 `{id, secret, code, expiresAt}` | an outside tool [asks for a key](../operations/security-model.html#a-tool-asks-for-its-key), without a token; with its key, for more spaces; `403 request.from_web_page`, `429 key_request.too_many` |
| POST | `/v1/key-requests/:id/collect` | `{secret}` | `{status: waiting}` or `{status: allowed, key?, id, …, wanted: [{bundle, state, spaces: [{spaceId, access, installed, shared?}]}]}` | without a token; the key comes once; `403 key_request.denied`, `404 key_request.not_found` |
| GET | `/v1/key-requests` | — (+ header `X-Any-Control-Token` on managed, as on PUT) | `{requests: [{id, code, app, name, keyId?, wanted, createdAt, expiresAt}], spaces: [{spaceId, name, shared?, bundles}], syncing}` | the server's owner only; a request's `wanted` is what the tool asks for; `spaces` has the spaces to choose from, with the marks of apps in `bundles`; `shared` is absent while the server does not know |
| PUT | `/v1/key-requests/:id` | `{decision, spaces?: [{spaceId, access, bundles?}], allSpaces?}`; `decision` is `allow` or `deny` | 204 | the server's owner only; what it names counts, not what was asked; `404 key_request.not_found` |
| GET | `/v1/openapi.json` | — | OpenAPI 3.1 document | 404 on the mobile build |

```bash
curl http://127.0.0.1:2046/v1/health        # any status
```

## Auth

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| GET | `/v1/auth` | `?wait=<revision>` | `{revision, authorized, accountId?, login?, mode, capabilities: {deauthorize, switchAccount, shutdown, pair}, accounts: [{id, default?}]}` | `login: {accountId, sync, networkPeers, localPeers, globalPeers}` while a login waits for the account's first sync (`authorized` is then false); `mode` is `standalone` or `managed`; clients branch on the capability bits (`pair` reports whether relay-only pairing is enabled); `accounts` lists wallets on disk (standalone only, `[]` on managed); `revision` moves when `authorized`, `accountId` or `login` changes and with the server's own changes to `accounts`, and `?wait` answers once it has moved, or after 25 s with the same reply |
| POST | `/v1/auth` | `{}` \| `{mnemonic, index?, replace?}` \| `{accountKey, replace?}` \| `{accountId}` (+ header `X-Any-Control-Token` on managed) | `{accountId, created, mnemonic?, alreadyAuthorized?, login?}` | creates an account, logs in with a mnemonic or base64 32-byte Ed25519 `accountKey` seed, or selects a local wallet, and boots the engine in place; a reply with `login` is a login that opens after the account's first sync (`503 auth.login_pending` on other routes but `DELETE /v1/account/deletion` and `POST /v1/account/access-code` until then); the running account answers `200 {alreadyAuthorized: true}`; `replace: true` switches a managed server in place; `mnemonic` returned once, only when generated |
| POST | `/v1/auth/derive` | `{mnemonic, index?}` (+ header `X-Any-Control-Token` on managed) | `{accountId, accountKey}` | owner-only, loopback `Host` enforced unconditionally; derives `{accountId, accountKey}` (base64 32-byte Ed25519 seed) without touching disk or booting an engine (`400 auth.bad_mnemonic`) |
| DELETE | `/v1/auth` | header `X-Any-Control-Token` | 204 | managed only: tears the account down in place, the server stays up unauthorized (`403 auth.not_managed` on standalone) |
| DELETE | `/v1/auth/login` | header `X-Any-Control-Token` on managed | 204 | discards a login that waits for its first sync: ends it and removes its account dir (keys, data, state); either mode; with no account running `204` and nothing removed; `409 auth.already_authorized` for an open account, `409 auth.login_not_discardable` when the dir may hold an account that was open |
| POST | `/v1/auth/pair` | `{mode: display\|scan, payload?, deviceName?}` (+ header `X-Any-Control-Token` on managed) | 201 `{pairingId, mode, payload?, expiresAt}` | owner-only, loopback `Host` enforced; starts a joiner [device pairing](../auth/pairing.html) session (`409 pair.disabled`, `409 pair.busy`, `409 auth.already_authorized` on authorized standalone) |
| GET | `/v1/auth/pair/:id` | — | `AuthPairSnapshot` | current joiner pairing state (`payload` cleared once terminal); `404 pair.not_found` |
| GET | `/v1/auth/pair/:id/subscribe` | — | SSE (`ready`, `snapshot`, `closed`) | live joiner pairing stream (`payload` omitted) |
| POST | `/v1/auth/pair/:id/code` | `{code}` | 204 | submits the 6-digit verification code (`400 pair.bad_code`, `409 pair.invalid_state`) |
| POST | `/v1/auth/pair/:id/confirm` | — | 204 | accepts the verified account offer (`409 pair.invalid_state`) |
| POST | `/v1/auth/pair/:id/claim` | — | `{accountId, accountKey}` | managed only: claims the paired 32-byte seed once after `granted` (`409 pair.already_claimed`, `409 pair.invalid_state`) |
| DELETE | `/v1/auth/pair/:id` | — | 204 | cancels an active joiner pairing session (idempotent; no-op once standalone login/completion committed — read `GET` or `GET /v1/auth` after 204 when racing completion) |

Errors: `400 auth.bad_mnemonic`, `400 auth.bad_account_key`, `400 request.invalid_field` (mnemonic/accountKey/accountId combined, `index` without `mnemonic`, `replace` without a credential, `accountId` on a managed server), `403 control.forbidden`, `403 auth.not_managed`, `404 auth.account_not_found`, `409 auth.account_in_use`, `409 auth.account_mismatch`, `409 auth.mnemonic_mismatch`, `409 auth.already_authorized`, `409 auth.login_not_discardable`, `409 auth.network_mismatch`, `400 auth.passkey_required`, `409 sdk.crdt_version_newer`, `500 auth.device_key_corrupt`, `500 auth.network_pin_corrupt`, `500 sdk.store_corrupt`, `507 storage.no_space`, plus `pair.*` codes ([Errors](errors.html)). Details: [Accounts](../auth/accounts.html) and [Device pairing](../auth/pairing.html).

```bash
curl -X POST http://127.0.0.1:2046/v1/auth -H 'Content-Type: application/json' -d '{}'      # any auth login
```

## Account and identities

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| GET | `/v1/account` | — | `{id, metadata?, techSpaceId, deletion?}` | `deletion` is the deletion state below, as the network last gave it; never waits for the network. A key without full access gets neither it nor `techSpaceId` |
| PUT | `/v1/account/metadata` | `{name?, description?}` | 204 | at least one field (`400 request.missing_field`), both replaced; `iconCid` is refused (`400 request.invalid_field`); the profile is encrypted — contacts see it only after a shared-space or 1-1 key exchange |
| PUT | `/v1/account/icon` | raw raster-image body; `?name=` | `{name?, description?, iconCid}` | the avatar; type read from the bytes (`415 account.icon_not_image`), 1 MiB cap (`413 account.icon_too_large`), empty body `400 request.missing_field` |
| GET | `/v1/account/icon` | `?sig` | image bytes (Range) | `404 account.icon_not_found`, `409 file.not_available` |
| DELETE | `/v1/account/icon` | — | 204 | no-op without an avatar |
| POST | `/v1/account/access-code` | `{code}` | `{status: accepted\|already_redeemed, redemptionId?}` | signs the code with the account key and relays it to the invite service at `access.redeemUrl` (also answers while a login waits for its first sync); `409 access.disabled` without one; refusals are `access.*` with the service's code in `details.code` |
| GET | `/v1/account/limits` | — | `{storage?: {limitBytes, usageBytes, fetchedAt}, sharedSpaces?: {limit, fetchedAt}, childSpaces?: {limit, fetchedAt}}` | what the network grants the account; waits for the network at most 5 s, and not at all while it is failing or slow; each part is the network's last answer (`fetchedAt`), omitted when it never answered on this device; never fails on an unreachable network |
| POST | `/v1/account/deletion` | — | `{state: active\|pending\|deleted, deleteAt?, fetchedAt}` | asks the network to delete the account: every space it owns is pending until `deleteAt` and may stop syncing; nothing changes on the device; managed: control token; `409 account.deletion_pending`, `409 account.deleted`, `409 account.not_on_network`, `409 space.has_children` while a space it owns holds a child space of another account, `503 account.network_unavailable` |
| DELETE | `/v1/account/deletion` | — | `{state, deleteAt?, fetchedAt}` | reverts a pending deletion; also answers while a login waits for its first sync; managed: control token; `409 account.deletion_not_pending`, `409 account.deleted`, `409 account.not_on_network`, `503 account.network_unavailable` |
| GET | `/v1/identities` | — | `{identities: [IdentityInfo]}` | account-global directory of every identity encountered; carries no rights |
| GET | `/v1/identities/:identity` | — | `IdentityInfo` | `404 identity.not_found` |
| GET | `/v1/identities/:identity/icon` | `?sig` | image bytes (Range) | the avatar the row's `iconCid` names, fetched by content address; `404 identity.icon_not_found`, `409 file.not_available` |
| GET | `/v1/identities/subscribe` | — | SSE `identities` frames | see [Events](events.html) |

`IdentityInfo` = `{identity, name?, description?, iconCid?, spaceIds}`. Details: [Identities](../auth/identities.html).

## Spaces

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| POST | `/v1/spaces` | `{name?, description?, iconCid?, spaceType?, anySpaceType?, parentSpaceId?}` | 201 `SpaceInfo` | `spaceType` is `any.space`, also when empty, or `any.organization`; with `parentSpaceId` a [child](../collaboration/child-spaces.html) of that organization, of type `any.organization.space`, created locally; `anySpaceType` is a lowercase slug of at most 64 characters (`[a-z0-9][a-z0-9._-]*`), given at create only (the server writes it on the account's derived agent space), for a child too, which takes none from its organization; `400 request.invalid_field` for another `spaceType`, for a `parentSpaceId` that is not a space id, and for an `anySpaceType` of another shape; `404 space.not_found`, `409 space.deleted`, `409 space.not_accepted`, `409 space.parent_invalid` for the parent, `403 space.parent_permission_denied` when its live ACL (when loaded) or row shows the account's role below `writer` (`details.parentSpaceId`); `409 space.derived_exists` while this device holds the account's derived space for that `anySpaceType` |
| GET | `/v1/spaces` | `?status=all\|<status>` | `{spaces: [SpaceInfo]}` | active-only by default; deleted rows stay as tombstones |
| POST | `/v1/spaces/query` | snapshot body + `dataset?` (`spaces` \| `profile`) | `{records, total?, hasNext?}` | raw tech-space rows; other datasets `400 request.invalid_field` |
| POST | `/v1/spaces/query/subscribe` | same | SSE | see [Space list](../realtime/space-list.html) |
| GET | `/v1/spaces/:spaceId` | — | `SpaceInfo` | non-active rows are served from the index without loading the space; a deleted id reads `200` with `status: "deleted"` |
| PATCH | `/v1/spaces/:spaceId` | `{name?, description?, iconCid?}` | 204 | absent = keep, `""` = clear; at least one field; mirror is async; `403 space.read_only` |
| PATCH | `/v1/spaces/:spaceId/settings` | `{set: {k: scalar}, unset: [k]}` | 204 | account-private per-space settings; `notifyMode` = `all\|mentions\|none`; the key `anySpaceType` is refused (`400`) |
| POST | `/v1/spaces/:spaceId/sync` | — | 204 | forces one head-sync round; blocks until done |
| DELETE | `/v1/spaces/:spaceId` | — | 204 | real offline-first deletion; on a `joining` row it withdraws the request (`409 account.plan_required` without a sync plan, `409 acl.space_deleted` when the space is deleted on the network or its owner's account deletion is pending); the delete of an organization the account owns, or whose owner this device does not know, needs the coordinator, waited for at most 5 s: `503 network.unreachable` when no answer settles it, with nothing written on this device and the deletion possibly pending on the network: repeat the call, `204` once the delete is done; `409 space.derived_undeletable`, `404 space.not_found`, `409 space.has_children` while `GET …/children` still lists a child, or with `details.childSpaceId` for one in the account's own space list, which that list does not show when no node holds it |
| POST | `/v1/spaces/:spaceId/retry-push` | — | 204 | asks the coordinator now to accept a refused child; a refusal answers its code and sets `refusal`: `403 space.parent_permission_denied`, `409 space.child_limit_reached`, `409 space.parent_not_available`, `409 space.parent_deleted`, `409 space.parent_invalid`, `409 acl.limit_reached` for the account's limit of spaces (`space_limit_reached`); `409 account.plan_required` without a sync plan, with `refusal` unchanged; `409 account.deletion_pending` or `409 account.deleted` for an account the coordinator accepts no space of, by the deletion state this device keeps, with `refusal` unchanged; `409 space.not_child`, `409 space.not_stored`, `400 request.invalid_field` for an id that is not a space id, `503 network.unreachable` when the coordinator is out of reach or a node gives no answer about the child's own parent |
| GET | `/v1/spaces/:spaceId/children` | — | `{children: [{id, status}]}` | every child of a parent, for its admins and owner; `status` is `active\|deletion_pending`, a child in deletion staying listed until its deletion is final; the type is not checked: `{"children": []}` for a space that is not an organization, so an empty list does not say the space can have children, `type` in its `SpaceInfo` does; `403 space.parent_permission_denied`, `404 space.not_found`, `409 space.not_pushed` for a parent created a moment ago until it is pushed, then `409 space.parent_not_available` until its ACL is on the network, the code of its refusal for a refused child, `409 space.deleted`, `503 network.unreachable` |
| GET | `/v1/children/:childId/members` | — | `{members: [{identity, permission, status}], rotationPending}` | a child from the parent side, by the child's id; no names; `rotationPending` while members removed from the parent side still hold the child's key; `404 space.not_found`, `409 space.deleted`, `409 space.not_child`, `503 network.unreachable` |
| POST | `/v1/children/:childId/acl/remove` | `{identities}` | 204 | parent's admin or owner, nobody else; the read key is not changed; `400 request.invalid_field` for an identity listed more than once; `403 space.parent_permission_denied`, `403 acl.forbidden`, `404 members.not_found`, `404 space.not_found`, `409 account.plan_required`, `409 space.deleted`, `409 space.not_child`, `503 network.unreachable` |
| POST | `/v1/children/:childId/acl/ownership` | `{newOwner, oldOwnerPerm}` | 204 | parent's owner, or the child's own owner; the new owner is a member of the parent (`409 acl.not_parent_member`); the previous owner keeps `oldOwnerPerm`, `reader`, `writer` or `admin` (`400` otherwise); same errors |
| DELETE | `/v1/children/:childId` | — | 204 | parent's owner, or the child's own owner; deletes the child for all its members; `204` again for a child already in deletion; `403 space.parent_permission_denied`, `404 space.not_found`, `409 space.not_child` (also an active top-level space of another account), `503 network.unreachable` |
| POST | `/v1/spaces/join` | `{inviteToken, metadata?}` | 201 \| 202 `SpaceInfo` | 202 while the request awaits approval (status `joining`); guest tokens auto-detected (201 once loaded, 202 while loading); `400 invite.invalid`; `409 account.plan_required` on a member token without a sync plan; `410 invite.revoked` once the owner revoked or replaced a request-to-join invite; `409 space.deleted` or `409 acl.space_deleted` on a deleted space this account owns; `409 space.already_member` for an active member (revoked invite or not), or a guest token for a space tracked outside guest mode (`202` with the `joining` row while a member request is pending); `409 acl.limit_reached`, with no row written, for a new request when the plan of the space's owner allows at most one reader and one writer (`202` when the account's request stands on the ACL already); for a child space `409 acl.not_parent_member` when this account is not a member of its parent, `409 space.parent_not_available` while the parent's ACL is not on the network yet, `409 space.parent_deleted` when the parent is deleted or in deletion |
| GET | `/v1/spaces/:spaceId/datasets` | — | `{datasets: [{name, schema, owners?, module, shared?, indexes?}]}` | JSON Schema with `x-scope` per field; `owners` = the types whose parts declare the storage collection; `shared: true` marks a shared dataset; `indexes` lists its valid declared indexes, `[{key, fields, sparse?}]` |
| GET | `/v1/datasets` | — | `{datasets: [{name, schema}]}` | tech-space system datasets |
| POST | `/v1/spaces/:spaceId/search` | `{query, scopes?, limit?, mode?, require?, exclude?, maxData?, passages?, filter?}` | `{hits, mode, vectorStatus, truncated?, scoreScale?}` | local index, not an SDK method; `mode` is `hybrid` (default), `fts`, `vector` or `title`; `hybrid` and `fts` lead with the objects whose name matches, marked `match` on the hit, and `title` lists those alone (no `scopes` / `passages`: `400 request.invalid_field`); `limit` counts records (default 10), `passages` ≤ 10; `filter` is an objects-query filter on the host object's row, `truncated` marks a short filtered page that may not be exhaustive; `400 filter.invalid`, `400 filter.unknown_operator`, `409 index.disabled`, `400 index.no_embedder`, `503 index.embedder_unavailable`, `400 search.bad_mode`, `400 search.bad_scope`, `503 index.not_ready` |

`SpaceInfo` fields worth knowing: `spaceIndexObjectId`, `createdAt`, `type` and `spaceType` (`any.space` \| `any.organization` \| `any.organization.space` \| `any.onetoone`), `anySpaceType` (what the account uses the space for, `bao` for its agent space; account-private), `author`, `ownRole` (`owner\|admin\|writer\|reader\|guest\|none`), `settings`, `push`, `derived`, `upgradeRequired` (`true` when the space holds newer-version changes and refuses synced writes until upgraded), `status`, `parentSpaceId` and `refusal` (`parent_not_available\|parent_deleted\|parent_invalid\|parent_permission_denied\|child_limit_reached\|space_limit_reached\|has_children`) of a [child space](../collaboration/child-spaces.html).

```bash
curl -X POST http://127.0.0.1:2046/v1/spaces -H 'Content-Type: application/json' -d '{"name":"Notes"}'
curl -X PATCH http://127.0.0.1:2046/v1/spaces/$SP -H 'Content-Type: application/json' -d '{"name":"Project Phoenix"}'   # any space update $SP --name "Project Phoenix"
```

### One-to-one and direct-add invites

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| POST | `/v1/spaces/one-to-one` | `{otherIdentity}` | 201 `SpaceInfo` | initiate / accept-by-peer / un-decline; `400 request.missing_field`, `400 request.invalid_field` (self-pairing) |
| POST | `/v1/spaces/one-to-one/register-incoming` | `{peerIdentity, displayHint?}` | 204 | out-of-band discovery, idempotent |
| POST | `/v1/spaces/:spaceId/one-to-one/accept` | — | 200 `SpaceInfo` | |
| POST | `/v1/spaces/:spaceId/one-to-one/decline` | — | 204 | synced, sticky |
| POST | `/v1/spaces/:spaceId/invite/accept` | — | 200 \| 202 `SpaceInfo` | `409 space.not_invite_pending`, `409 space.not_a_member`, `404 space.not_found` |
| POST | `/v1/spaces/:spaceId/invite/decline` | — | 204 | synced, sticky, non-terminal |

Pending rows are discovered through `GET /v1/spaces?status=one_to_one_pending` / `?status=invite_pending`. See [One-to-one](../collaboration/one-to-one.html).

## Bundles

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| POST | `/v1/spaces/:spaceId/bundles` | `{id, name?, rootType?, rootCollections?, rootProperties?, derived?, parts?, properties?, xKey?, collection?, layout?, hidden?}` | `{bundle, installed}` | adopt-or-install; a bundle may declare a definition on its root — a type (`parts`, `properties`, `xKey`, `layout`, `hidden`) or, with `collection: true`, a collection (`properties`, `xKey`, `hidden`; `parts` / `layout` refused). A declaring root hosts its own values and records; `rootType` is required when the body declares nothing and refused next to a declaration. `409 bundle.not_ready`, `400 request.missing_field`, `400 type.not_found`, `400 collection.not_found`, `410 object.deleted`, `400 property.format_violation`, `409 type.xkey_conflict`, `400 dataset.module_reserved`, `409 bundle.reserved` for a `system:` id, `403 token.forbidden` for a [key](../operations/security-model.html#keys-for-outside-tools) with an `app:` id that is not its app's |
| GET | `/v1/spaces/:spaceId/bundles` | — | `{bundles: [Bundle], synced}` | answers only from a registry that has reached this device, else `409 bundle.not_ready`; a reply is definitive: an absent bundle is not installed |
| GET | `/v1/spaces/:spaceId/bundles/:bundleId` | — | `{bundle, synced}` | `404 bundle.not_found` |
| POST | `/v1/spaces/:spaceId/bundles/:bundleId/resolve` | `{loserRootId}` | 204 | `409 bundle.loser_not_ready`, `409 bundle.not_loser` |
| DELETE | `/v1/spaces/:spaceId/bundles/:bundleId` | — | 204 | uninstall: the losers, then the winner, once every one is on this device; idempotent. `409 bundle.loser_not_ready` / `409 bundle.not_ready` while a tree is not local (retry), `409 object.derived_undeletable`, `404 bundle.not_found`, `403 space.read_only` |
| POST | `/v1/spaces/:spaceId/bundles/:bundleId/children` | `{seed, type, collections?}` | `{objectId}` | deterministic child; `type` set on first materialization, missing collections added on every call; `409 bundle.not_ready` |

```bash
curl -X POST http://127.0.0.1:2046/v1/spaces/$SP/bundles \
  -H 'Content-Type: application/json' -d '{"id":"notes/v1","name":"Notes","xKey":"notes","hidden":true,"parts":[{"key":"body","datasets":[{"module":"editor"}]}]}'
```

Full semantics in [Bundles](../collaboration/bundles.html).

## Catalog

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| GET | `/v1/catalog` | — | `{usecases}` | the server's well-known `system:` bundles, grouped into usecases |
| GET | `/v1/catalog/:usecaseId` | — | usecase | `404 catalog.not_found` |
| POST | `/v1/catalog/:usecaseId/setup` | `{spaceId}` | `{usecase, bundles: [{usecase, id, bundle, installed, typeId?, collectionId?, properties?, miniapp?}]}` | idempotent adopt-or-install, dependencies first; `typeId` for a bundle declaring a type, `collectionId` for one declaring a collection; `properties` maps xKey → propId; `409 type.xkey_conflict`, `409 bundle.not_ready`, `405 space.unsupported` on the tech space |

`wiki` is the usecase that gives a space its tree — a **collection** pages are filed under ([Objects](../database/objects.html)).

## Objects

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| POST | `/v1/spaces/:spaceId/objects` | `{type?, collections?, initialProperties?, from?}` | 201 `{objectId}` | closed vocabulary (`400 request.unknown_field`); `type` required unless `from` is set (`400 request.missing_field`; `page` is the plain document), `initialProperties` keyed by owner; `from` copies an object — its type, collections minus the built-in markers, values and parts' records; a `template` member stamps `any.template` ([Templates](../database/templates.html)); `400 template.type_mismatch` when `type` differs from the source's, `409 template.record_refused` when a source record no longer passes its dataset's rules; nothing else appended server-side — the tree is the wiki usecase's collection ([Objects](../database/objects.html)); `400 type.not_a_type` for a collection id in `type`, `400 collection.not_a_collection` for a type id in `collections`, `400 collection.limit_exceeded` above 64 direct collections, `400 type.reserved_carrier` for a type only its own root may carry, `400 membership.meta_type` for a meta id (`any`, `type`, `collection`, `spaceIndex`) |
| POST | `/v1/spaces/:spaceId/objects/query` | snapshot body | `{records, total?, hasNext?}` | cross-object `objects` storage collection |
| POST | `/v1/spaces/:spaceId/objects/query/subscribe` | snapshot body | SSE | |
| POST | `/v1/spaces/:spaceId/objects/aggregate` | `{pipeline, groupLimit?, accumArrayLimit?, memoryLimitBytes?, explain?}` | `{records}` \| `{plan}` | `400 aggregate.bad_pipeline`, `400 aggregate.limit_exceeded` |
| GET | `/v1/spaces/:spaceId/objects/:objectId` | — | `{objectId, record}` | the raw `objects` row; `404 object.not_found`, `410 object.deleted` |
| DELETE | `/v1/spaces/:spaceId/objects/:objectId` | — | 204 | tombstones the row, then tears down the tree; `404 sdk.not_found`, `410 object.deleted`, `409 object.derived_undeletable`, `403 space.read_only` |

```bash
curl -X POST http://127.0.0.1:2046/v1/spaces/$SP/objects \
  -H 'Content-Type: application/json' -d '{"type":"page","initialProperties":{"any":{"name":"Dune"}}}'
curl -X POST http://127.0.0.1:2046/v1/spaces/$SP/objects/query \
  -H 'Content-Type: application/json' -d '{"filter":{"any.type":"page"},"sort":["-modifiedAt","-id"],"limit":20}'
```

Every `objects` row carries derived `author`, `createdAt`, `spaceId`, `modifiedAt`, `modifiedBy` (instants as `{"$date": …}`; `modifiedBy` is the identity that signed the change `modifiedAt` names). See [Objects](../database/objects.html) and [System fields](../database/system-fields.html).

### Links and backlinks

Reads over the link index the search indexer maintains — not SDK methods. All answer `409 index.disabled` when the index is off and reflect a write after the indexer's debounce.

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| GET | `…/objects/:objectId/backlinks` | `?record&dataset` \| `?prop`, `?kind` (repeatable), `?limit` | `{object: [Link], parts: [Link], truncated?}` | edges pointing at the object itself vs one of its records or property values; `limit` default and max 500; unknown full ids answer empty lists |
| GET | `…/objects/:objectId/links` | same narrowing, `?dataset` alone | `{links: [Link], truncated?}` | edges whose source is the object |
| GET | `/v1/backlinks` | `?target=<global any:// uri>`, `?kind`, `?limit` | `{spaces: [{spaceId, object, parts, truncated?}]}` | across every indexed space; a bare in-space URI is `400 request.invalid_field` |

`Link` = `{source: {spaceId, objectId, dataset, recordId, typeId?}, kind, target: {uri, kind, spaceId?, objectId?, dataset?, recordId?, propId?, identity?, fileId?}}`; `kind` is `mention`, `link`, `card`, `embed` or `relation`; an identity target (`u`) has no `spaceId`. A change publishes a device-scope `links.updated` event naming the moved targets. See [Links](../types/links.html).

### Editor (blocks and markdown)

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| GET | `…/objects/:objectId/editor/:collection/markdown` | — | `{content, version}` | render transform over the editor storage collection (`editor_blocks` or `<typeId>_<key>`); `404 dataset.not_found` when no editor part in the space declares `:collection` |
| PUT | `…/objects/:objectId/editor/:collection/markdown` | `{content, ifVersion?}` | `{inserted, updated, deleted, unchanged, version}` | parse → diff → per-block ops; `409 markdown.conflict` when the document moved past `ifVersion`; `400 markdown.block_too_large` (also on PATCH and append); every editor write answers `400 dataset.not_declared` when the object's type does not declare that storage collection |
| PATCH | `…/objects/:objectId/editor/:collection/markdown` | `{edits: [{oldText, newText, replaceAll?}]}` | PUT shape without `version` | all-or-nothing; `400 markdown.no_match`, `markdown.ambiguous_match`, `markdown.overlapping_edits` |
| POST | `…/objects/:objectId/editor/:collection/markdown/append` | `{content}` | PUT shape, `inserted` only, no `version` | O(fragment), no diff |
| POST | `…/objects/:objectId/editor/:collection/blocks` | `{type, style?, text?, nav?}` | 201 write result | `recordIds[0]` is the block id; `400 blocks.type_required` |
| PATCH | `…/objects/:objectId/editor/:collection/blocks/:blockId` | `{set: {"dotted.path": v}, unset: [path]}` | write result | required fields cannot be unset; `404 blocks.not_found` |
| DELETE | `…/objects/:objectId/editor/:collection/blocks/:blockId` | — | write result | no cascade to children; `404 blocks.not_found` |

Reads: `POST /v1/spaces/:spaceId/query` with `{"objectId", "dataset": "editor_blocks", "sort": ["nav.pos", "id"]}` — a document is read whole. See [Editor](../types/editor.html) and [Markdown import/export](../database/markdown-import-export.html).

## Data plane

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| POST | `/v1/spaces/:spaceId/query` | snapshot body + `objectId`, `dataset` | `{records, total?, hasNext?}` | per-object dataset; `404 object.not_found`, `400 dataset.unknown` |
| POST | `/v1/spaces/:spaceId/query/subscribe` | same + `mailboxCapacity?`, `driftBudgetPercent?` | SSE | frames in [Events](events.html) |
| POST | `/v1/spaces/:spaceId/aggregate` | `{objectId, dataset, pipeline, …}` | `{records}` \| `{plan}` | snapshot-only; `400 dataset.unknown` |
| POST | `/v1/spaces/:spaceId/datasets/query` | snapshot body + `dataset` | `{records, total?, hasNext?}` | a shared dataset across its objects; each record's `id` is `<objectId>/<recordId>`, `_objectId` names its object; `400 dataset.not_shared`, `405 space.unsupported` on the tech space |
| POST | `/v1/spaces/:spaceId/datasets/query/subscribe` | same + `mailboxCapacity?`, `driftBudgetPercent?` | SSE | a deleted object's records leave as `removed` in batches with an empty `versionId` |
| POST | `/v1/spaces/:spaceId/datasets/aggregate` | `{dataset, pipeline, …}` | `{records}` \| `{plan}` | snapshot-only; `400 dataset.not_shared` |
| POST | `/v1/spaces/:spaceId/modify` | `{objectId, dataset, records: [{id, upsert?, ops}], traceIds?, scope?}` | write result | `scope: "local"` for device-local fields only; a write onto a tombstoned record comes back as a `rejections` entry; `400 dataset.unknown`, `400 dataset.not_declared`, `400 record.wrong_object` |
| POST | `/v1/spaces/:spaceId/upsert` | `{objectId, dataset, records: [{id, fields}], pageSize?, traceIds?}` | `{pages, created, updated, skipped, rejections}` | idempotent; `400 upsert.requires_user_ids`, `400 dataset.unknown`, `400 dataset.not_declared` |
| POST | `/v1/spaces/:spaceId/delete-records` | `{objectId, dataset, recordIds}` | write result | `400 record.wrong_object`, `409 dataset.undeletable` |

On a [shared dataset](../database/runtime-datasets.html#shared-datasets) a write's record id is the plain record id, or the `<objectId>/<recordId>` of a record of the request's own `objectId`; another object's record is `400 record.wrong_object` on `modify` and `delete-records`, and a per-record rejection on `upsert`.

Snapshot body (closed field set — unknown keys `400 request.unknown_field`):

```json
{ "objectId": "obj", "dataset": "chat_messages",
  "filter": {"unread": true}, "sort": ["-_ver.id", "-id"],
  "limit": 50, "includeTotal": true,
  "projection": {"text": 1, "creator": 1} }
```

`projection` (dotted paths → `1` include / `-1` exclude; `id` always ships, `_ver` narrows to match) shapes snapshot rows and every record in `changes` frames. `includeDeleted: true` (snapshot `…/query` only) returns record tombstones next to live rows. Filter faults: `400 filter.unknown_operator`, `400 filter.invalid`. A serialized-nil `objectId` is `400 object.id_required`. Grammar in [Reading data](../database/reading-data.html); pipelines in [Aggregation](../database/aggregation.html).

```bash
curl -X POST http://127.0.0.1:2046/v1/spaces/$SP/modify -H 'Content-Type: application/json' -d '{
  "objectId":"'$OBJ'","dataset":"notes",
  "records":[{"id":"","upsert":true,"ops":[{"type":"$set","path":"","value":{"title":"x"}}]}]}'
curl -X POST http://127.0.0.1:2046/v1/spaces/$SP/datasets/query \
  -H 'Content-Type: application/json' -d '{"dataset":"'$T'_hours","sort":["-start","-_objectId","-id"],"limit":48}'   # any query-subscribe $SP --all-objects --dataset ${T}_hours --sort -start,-_objectId,-id --limit 48
```

## Version history

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| GET | `…/objects/:objectId/history` | `?dataset&recordId&traceId&author&limit&cursor&coalesce&coalesceWindow` | `{changes, cursor}` | newest-first DAG order; `limit` default 50, cap 200 |
| GET | `…/objects/:objectId/history/diff` | `?version&base?&dataset?&recordIds?` | `{base, version, datasets}` | no `base` = effect diff against parents |
| GET | `…/objects/:objectId/history/:version` | `?dataset?` | records grouped by dataset | `413 history.view_too_large` |
| GET | `…/objects/:objectId/history/:version/datasets/:dataset/records/:recordId` | — | `{exists, deleted?, record?}` | record fast path; on a shared dataset `:recordId` is the plain record id |

A version is a `changeId`. Errors: `404 history.version_not_found`, `404 history.truncated` (reserved). `chat_messages` opts out of history. See [Version history](../database/version-history.html).

## Types, collections and properties

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| GET | `/v1/spaces/:spaceId/types` | `includeHidden?` | `{types}` | built-ins `any`, `spaceIndex`, `type`, `collection` first, then the registered hidden `page` / `dataview`, then user types; hidden types (the hidden built-ins, and any type created, patched or installed with `hidden: true`) only with `includeHidden=true` |
| POST | `/v1/spaces/:spaceId/types` | `{name?, description?, iconCid?, xKey, layout?, hidden?, meta?}` | 201 `{typeId}` | `400 type.xkey_required`, `409 type.xkey_conflict` (one handle namespace with collections); properties and parts are added through their own routes |
| GET | `/v1/spaces/:spaceId/types/:typeId` | — | `TypeInfo` | `404 type.not_found`, `410 object.deleted`; `400 type.not_a_type` for a user collection id |
| DELETE | `/v1/spaces/:spaceId/types/:typeId` | — | 204 | objects of the type keep its id; `400 type.registered` (built-in or registered), `400 type.not_a_type` (a user collection), `404 type.not_found`, `410 object.deleted`; `403 space.read_only`, `409 object.derived_undeletable` |
| GET | `…/types/:typeId/properties` | — | `{properties: [PropertyDef]}` | `404 type.not_found`, `410 object.deleted`; `200 []` means "no properties yet" |
| POST | `…/types/:typeId/properties` | `{name?, description?, kind, xKey?, xFormat?, meta?, scope?}` | 201 `{propId}` | `kind` required and pinned (`string`, `number`, `boolean`, `array`, `object`, `datetime`); `xFormat` is the descriptor ([Types and properties](../database/types-and-properties.html)); `meta` takes only `index`; `400 property.format_invalid`, `409 property.xkey_conflict`, `400 type.registered` |
| PATCH | `…/types/:typeId/properties/:propId` | `{set, unset}` | 204 | `name`, `description`, `xKey`, `meta.index`, `xFormat.*` leaves; `400 property.immutable`, `400 property.format_invalid`, `409 property.xkey_conflict`, `404 sdk.not_found` |
| DELETE | `…/types/:typeId/properties/:propId` | — | 204 | tombstone; values not cleaned up |
| PATCH | `…/types/:typeId` | `{name?, description?, iconCid?, layout?, hidden?, meta?}` | 204 | rendering slice, the hidden flag and the per-key meta bag (`null` unsets a key); `400 type.registered`, `404 type.not_found`, `410 object.deleted` |
| GET | `…/types/:typeId/parts` | — | `{parts: [{id, key, name?, icon?, pos?, hidden?, ui?, uses?, datasets: [DatasetDef]}]}` | |
| POST | `…/types/:typeId/parts` | `{key, name?, icon?, pos?, hidden?, ui?, uses?, datasets?: [dataset draft]}` | 201 `{partId}` | one change; `409 dataset.key_conflict`, `400 dataset.decl_invalid`, `400 dataset.module_unknown`, `400 dataset.module_reserved`, `409 dataset.module_owned` |
| PATCH | `…/types/:typeId/parts/:partId` | `{set, unset}` | 204 | `name`, `icon`, `pos`, `hidden`, `ui`, `uses`; `400 dataset.immutable` |
| DELETE | `…/types/:typeId/parts/:partId` | — | 204 | removes the part and its datasets |
| POST | `…/types/:typeId/parts/:partId/datasets` | `{key?, module?, displayName?, idRule?, deleteBy?, search?, shared?, fields, indexes?, …}` | 201 `{datasetDefId, collection}` | the storage collection is `<typeId>_<key>`, or the module's canonical one when a module dataset names no key or that canonical name; a records dataset requires a key (`400 request.missing_field`) and at least one field or `dynamic: true`; `shared` and `indexes` are records-only; `409 dataset.key_conflict`, `400 dataset.decl_invalid` |
| GET | `…/types/:typeId/datasets` | — | `{datasets: [DatasetDef]}` | flat compiled view; each carries its storage `collection`, `module`, `partId`, and `shared?`, `indexes?: [{id, key, fields, sparse?, invalid?, invalidReason?}]` |
| PATCH | `…/types/:typeId/datasets/:defId` | `{set, unset}` | 204 | display leaves only; `400 dataset.immutable` |
| DELETE | `…/types/:typeId/datasets/:defId` | — | 204 | |
| POST | `…/types/:typeId/datasets/:defId/fields` | field def | 201 `{fieldDefId}` | never `required` |
| PATCH | `…/types/:typeId/datasets/:defId/fields/:fieldId` | `{set, unset}` | 204 | `name`, `description`, `xFormat.*`; `400 dataset.immutable` |
| DELETE | `…/types/:typeId/datasets/:defId/fields/:fieldId` | — | 204 | removing the last field of a non-dynamic dataset, a required creator stamp, or a field a declared index names is `400 dataset.decl_invalid` |
| POST | `…/types/:typeId/datasets/:defId/indexes` | `{key, fields, sparse?}` | 201 `{indexDefId}` | one to four fields; at most eight indexes per dataset; pinned; `400 dataset.decl_invalid`, `409 dataset.module_owned`, `404 sdk.not_found` |
| DELETE | `…/types/:typeId/datasets/:defId/indexes/:indexId` | — | 204 | `404 sdk.not_found` |
| GET | `/v1/spaces/:spaceId/collections` | `includeHidden?` | `{collections}` | the meta row `collection` first, then the registered hidden `template`, `miniapp` and `bin`, then user collections |
| POST | `/v1/spaces/:spaceId/collections` | `{name?, description?, iconCid?, xKey, parentId?, hidden?, meta?}` | 201 `{collectionId}` | the type body minus `layout` plus optional `parentId`; `400 type.xkey_required`, `409 type.xkey_conflict`, `400 collection.registered` (built-in `parentId`), `409 collection.cycle`, `400 collection.depth_exceeded` |
| GET | `/v1/spaces/:spaceId/collections/:collectionId` | — | `CollectionInfo` | `404 collection.not_found`, `410 object.deleted`; `400 collection.not_a_collection` for a user type id |
| PATCH | `…/collections/:collectionId` | `{name?, description?, iconCid?, parentId?, hidden?, meta?}` | 204 | `400 collection.registered` on a built-in (or built-in `parentId`), `409 collection.cycle`, `400 collection.depth_exceeded`, `404 collection.not_found`, `410 object.deleted` |
| DELETE | `…/collections/:collectionId` | — | 204 | members keep its id; `400 collection.registered` (the meta row or a registered one), `400 collection.not_a_collection` (a user type), `404 collection.not_found`, `410 object.deleted`; `403 space.read_only`, `409 object.derived_undeletable` |
| GET/POST/PATCH/DELETE | `…/collections/:collectionId/properties[/:propId]` | as the `…/types` twins | as the `…/types` twins | one property surface: same bodies, same codes; a column write on a built-in is `400 type.registered` |
| GET | `/v1/spaces/:spaceId/properties/:objectId` | — | `{record}` | raw `objects` row |
| POST | `/v1/spaces/:spaceId/properties/:objectId/set/:ownerId` | `{patch: {propId: value}}` | write result | `ownerId` is the object's type, one of its collections, or a module namespace its type grants (`chat` for `chat.notifyMode`); routes by the props' declared scope; `400 property.format_violation`, `property.kind_mismatch`, `property.not_found`; `400 dataset.not_declared` for an owner the object does not have |
| POST | `…/properties/:objectId/type/:typeId` | — | write result | `$set any.type`, replacing the previous one (no unset; a raw `$unset` is `400 membership.type_required`); checks both ids (`404 object.not_found`, `404 type.not_found` / `410 object.deleted` for the type, `400 type.not_a_type`); `400 type.reserved_carrier`; `400 membership.meta_type` for a meta id |
| POST | `…/properties/:objectId/collections/:collectionId` | — | write result | idempotent `$addToSet any.collections`; checks both ids (`404 object.not_found`, `404 collection.not_found` / `410 object.deleted` for the collection, `400 collection.not_a_collection`, `400 collection.limit_exceeded` above 64 direct collections); `collections/bin` also stamps `bin.movedAt` / `bin.movedBy` |
| DELETE | `…/properties/:objectId/collections/:collectionId` | — | write result | idempotent `$pull`; checks neither id (the repair path); values and records stay as orphan data; `collections/bin` clears the stamps |

```bash
curl -X POST http://127.0.0.1:2046/v1/spaces/$SP/types -H 'Content-Type: application/json' -d '{"name":"Book","xKey":"book"}'
curl -X POST http://127.0.0.1:2046/v1/spaces/$SP/types/$T/properties \
  -H 'Content-Type: application/json' -d '{"name":"Rating","kind":"number","xKey":"rating"}'
curl -X POST http://127.0.0.1:2046/v1/spaces/$SP/collections -H 'Content-Type: application/json' -d '{"name":"Reading list","xKey":"reading_list"}'
curl -X POST http://127.0.0.1:2046/v1/spaces/$SP/properties/$OBJ/collections/$C
```

Values are keyed by `propId`, never `xKey`. See [Types and properties](../database/types-and-properties.html), [Collections](../database/collections.html) and [Runtime datasets](../database/runtime-datasets.html).

## Chat

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| POST | `…/objects/:objectId/chat/messages` | `{text?, replyToMessageId?, agent?, attachments?, context?, control?}` | 201 write result | text required unless `attachments` or `control` is set (`400 chat.text_required`); text ≤ 32 KiB (`400 chat.text_too_long`); `400 chat.reply_id_invalid`, `chat.agent_invalid`, `chat.attachments_invalid`, `chat.context_invalid`, `chat.control_invalid` |
| PATCH | `…/chat/messages/:msgId` | `{text, attachments?}` | write result | `attachments` replaces the whole map (`{}` clears, absent keeps); text may be empty only while an attachment stays (`400 chat.text_required`); `400 chat.attachments_invalid`, `403 chat.not_author`, `404 chat.not_found` |
| DELETE | `…/chat/messages/:msgId` | — | write result | own only |
| POST | `…/chat/messages/:msgId/reactions/:emoji` | — | write result | toggle; `400 chat.emoji_invalid` (empty or > 64 bytes) |
| POST | `…/chat/read-all` | — | 204 | |
| POST | `…/chat/messages/:msgId/read` | — | 204 | marks this and everything before it |
| POST | `…/chat/messages/:msgId/reactions-read` | — | 204 | |

Reads: `POST /v1/spaces/:spaceId/query` with `dataset: "chat_messages"`, `sort: ["-_ver.id", "-id"]`, a `limit`. See [Chat](../types/chat.html).

## Read state

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| GET | `/v1/spaces/:spaceId/read-state/unread` | `?cursor&limit` | `{changes, cursor}` | the changes that became unread on this device after `cursor` and still are, oldest arrival first; no `cursor` starts at the present; `limit` default 100, cap 1000; `400 request.invalid_field` (malformed `cursor` or `limit`); `405 space.unsupported` on the tech space |

A change is `{objectId, dataset, recordIds, tags, changeId}`. The cursor is opaque and the server keeps nothing between calls. See [Chat](../types/chat.html) § Chat list and notifications.

## Files

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| POST | `…/objects/:objectId/files` | raw body; `Content-Type`; `?name&variant&variantOf` | 201 `FileInfo` | body-limit exempt; `400 file.variant_invalid`; deleted object `410 object.deleted` |
| POST | `…/objects/:objectId/files/query` | snapshot body | `{records, total?, hasNext?}` | cleartext payload rows; `404 file.not_found` before first attach |
| POST | `…/objects/:objectId/files/query/subscribe` | snapshot body | SSE | |
| GET | `/v1/spaces/:spaceId/files` | `?objectId&limit` | `{files}` | |
| GET | `/v1/spaces/:spaceId/files/stats` | — | `{total, durable, inflight, limited, planRequired}` | |
| GET | `/v1/spaces/:spaceId/files/subscribe` | — | SSE `status` frames | local transitions only |
| GET | `/v1/spaces/:spaceId/files/:fileId` | — | `FileInfo` | `404 file.not_found` |
| GET | `/v1/spaces/:spaceId/files/:fileId/content` | `?variant`, `?sig` | bytes, Range/206 | `409 file.not_available` |
| GET | `/v1/spaces/:spaceId/files/:fileId/status` | — | status (`durable\|inflight\|limited\|plan_required`) | |
| POST | `/v1/spaces/:spaceId/files/:fileId/pin` | — | 204 | |
| POST | `/v1/spaces/:spaceId/files/:fileId/retry` | — | 204 | |
| POST | `/v1/spaces/:spaceId/files/:fileId/offload` | — | 204 | `409 file.not_durable` |
| DELETE | `/v1/spaces/:spaceId/files/:fileId` | — | 204 | variants cascade |
| GET | `/v1/files/cache` | — | `{size}` | all spaces |
| POST | `/v1/files/cache/free` | `{bytes}` | `{freed}` | LRU, never the only copy |
| POST | `/v1/files/cache/sweep` | — | 204 | |

```bash
curl -X POST -T photo.jpg -H 'Content-Type: image/jpeg' \
  "http://127.0.0.1:2046/v1/spaces/$SP/objects/$OBJ/files?name=photo.jpg"   # any file attach $SP $OBJ photo.jpg
```

See [Files](../files/index.html).

## Members, invites, ACL

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| GET | `/v1/spaces/:spaceId/members` | — | `{members: [Member], rotationPending}` | authoritative roster with `permission`; `rotationPending` while members removed without a read key change still hold the key |
| GET | `/v1/spaces/:spaceId/members/me` | — | `Member` | |
| GET | `/v1/spaces/:spaceId/members/requests` | — | `{requests: [{recordId, identity, name?, description?, iconCid?}]}` | pass `recordId` as `requestRecordId` to `acl/accept` |
| GET | `/v1/spaces/:spaceId/members/subscribe` | — | SSE `member` frames | |
| GET | `/v1/spaces/:spaceId/members/:identity` | — | `Member` | |
| POST | `/v1/spaces/:spaceId/invites` | — | 201 `{spaceId, inviteToken}` | one invite per space: `409 invite.duplicate` while this device's copy of the ACL holds one, revoke it to mint another; a mint that fails beside another one is safe to repeat; owner and admins (`403 acl.forbidden` for any other member); `409 acl.limit_reached` at the owner's shared-spaces limit, or on a plan of at most one reader and one writer; `409 space.derived_unshareable` on a derived space; `409 space.not_pushed` with `Retry-After: 30` while the space's first push has not landed, after a wait of up to 20 s, which the call's time bounds alone; `503 network.unreachable` when no coordinator or node can be reached; past the wait the call goes on on the server for one minute at most, and after a lost connection the invite is on `GET …/invites`; on a refused child the code of its refusal |
| GET | `/v1/spaces/:spaceId/invites` | — | `{invites: [{recordId, permission, inviteToken?}]}` | token only on the minting account's devices |
| GET | `/v1/spaces/:spaceId/invites/:recordId` | — | one invite | `404 invite.not_found` |
| DELETE | `/v1/spaces/:spaceId/invites` | — | 204 | revoke all |
| DELETE | `/v1/spaces/:spaceId/invites/:recordId` | — | 204 | `404 invite.not_found` |
| POST | `/v1/spaces/:spaceId/guest-key` | — | 201 `{spaceId, inviteToken}` | public read-only token; owner only, idempotent; `409 acl.no_guest_role` in an organization or a child space, and on a refused child the code of its refusal from a device that does not store it; `409 acl.limit_reached` at the owner's limit of shared spaces or of the space's readers; `409 space.derived_unshareable` on a derived space; `409 space.not_pushed` with `Retry-After: 30` while the space's first push has not landed, after a wait of up to 20 s, which the call's time bounds alone; `503 network.unreachable` when no coordinator or node can be reached; past the wait the call goes on on the server for one minute at most, and after a lost connection a repeated call answers the same token |
| DELETE | `/v1/spaces/:spaceId/guest-key` | — | 204 | rotates the read key; `404 guest_key.not_found`; `409 acl.no_guest_role` in an organization or a child space, and on a refused child the code of its refusal from a device that does not store it |
| POST | `/v1/spaces/:spaceId/acl/accept` | `{requestRecordId, permission}` | 204 | owner and admins, `admin` granted by the owner alone (`403 acl.forbidden`); `409 acl.limit_reached` at the owner's limit of readers or writers; in a child space `409 acl.not_parent_member` when the joiner left the parent, `409 space.parent_not_available` while the parent's ACL is not on the network yet, `409 space.parent_deleted` when the parent is deleted or in deletion; `409 acl.no_guest_role` for `guest` in an organization or a child space |
| POST | `/v1/spaces/:spaceId/acl/decline` | `{identity}` | 204 | |
| POST | `/v1/spaces/:spaceId/acl/permissions` | `{changes: [{identity, permission}]}` | 204 | `409 acl.limit_reached` at the owner's limit of readers or writers; `409 acl.no_guest_role` for a change to `guest` in an organization or a child space |
| POST | `/v1/spaces/:spaceId/acl/remove` | `{identities}` | 204 | rotates the read key; `400 request.invalid_field` for an identity listed more than once; `404 members.not_found` |
| POST | `/v1/spaces/:spaceId/acl/add` | `{accounts: [{identity, permission, metadata?}]}` | 204 | owner and admins, `admin` granted by the owner alone (`403 acl.forbidden`); added accounts see an `invite_pending` row; `409 acl.already_member` for a batch that names an account with a role in the space, with nothing sent and nobody of it added; `400 request.invalid_field` for a batch that names one account twice, none of its accounts with a role; `409 acl.limit_reached` at the owner's limit of shared spaces, readers or writers; in a child space `409 acl.not_parent_member` for an account outside the parent, `409 space.parent_not_available` while the parent's ACL is not on the network yet, `409 space.parent_deleted` when the parent is deleted or in deletion; `409 acl.no_guest_role` for an account added as `guest` in an organization or a child space; `409 space.derived_unshareable` on a derived space; `409 space.not_pushed` with `Retry-After: 30` while the space's first push has not landed, after a wait of up to 20 s, which the call's time bounds alone; `503 network.unreachable` when no coordinator or node can be reached; past the wait the call goes on on the server for one minute at most: after a lost connection read `GET …/members` before repeating, since a batch that names an account that is a member by then answers `409 acl.already_member`; on a refused child the code of its refusal |
| POST | `/v1/spaces/:spaceId/acl/ownership` | `{newOwner, oldOwnerPerm}` | 204 | `oldOwnerPerm` is `reader`, `writer` or `admin`: `400 request.missing_field` without it, `400 request.invalid_field` for another role; in a child space `409 acl.not_parent_member` when the new owner is not a member of the parent, `409 space.parent_not_available` while the parent's ACL is not on the network yet, `409 space.parent_deleted` when the parent is deleted or in deletion |
| POST | `/v1/spaces/:spaceId/acl/self-remove` | — | 204 | |
| POST | `/v1/spaces/:spaceId/acl/cancel-join` | — | 204 | joiner row reads `deleted`, re-request via `/v1/spaces/join`; `404 space.not_found`, `409 space.join_not_pending` |
| POST | `/v1/spaces/:spaceId/acl/stop-sharing` | — | 204 | drops everyone |

Permissions: `none`, `reader`, `guest`, `writer`, `admin`, `owner`. Member statuses: `unknown`, `joining`, `active`, `removed`, `declined`, `removing`, `canceled`. Guests writing get `403 space.read_only`; an ACL write without a sync plan is `409 account.plan_required`, and one on a space the network holds as deleted or in pending deletion is `409 acl.space_deleted` (this table's writes and `POST /v1/spaces/join` with a member invite); an ACL operation the caller's role does not allow is `403 acl.forbidden`, one naming an unknown request record `404 acl.record_not_found`; an ACL write or a join the network could not take is `503 network.unreachable`. See [Collaboration](../collaboration/index.html).

## Sync status and debug

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| GET | `/v1/spaces/:spaceId/sync-status` | — | `{spaceId, state, synced, total, networkPeers, localPeers, globalPeers, p2p, lastSyncedAt}` | `state`: `unknown\|offline\|plan_required\|syncing\|synced\|error` |
| GET | `…/sync-status/objects/:objectId` | — | `{objectId, state, lastSyncAt}` | unknown full ids answer `state: "unknown"` |
| GET | `…/sync-status/objects/:objectId/subscribe` | — | SSE `status` frames | |
| GET | `/v1/sync-status/subscribe` | — | SSE, every space | account-scoped |
| GET | `…/sync-status/peers` | — | — | `501 sdk.not_implemented` |
| GET | `/v1/spaces/:spaceId/debug` | — | per-peer headsync counters | diagnostic, unstable |
| GET | `…/debug/objects/:objectId` | — | tree + sync snapshot | locks the tree; don't poll |
| GET | `/v1/debug/p2p` | — | LAN discovery snapshot | |

See [Sync status](../realtime/sync-status.html) and [Debugging](../operations/debugging.html).

## Events and processes

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| POST | `/v1/events` | `{type, scope, spaceId?, target?, data?}` | `{subscribers}` | `sender` server-stamped; `data` ≤ 64 KiB (`400 events.payload_too_large`); `409 events.no_read_key`, `409 events.too_many_patterns`, `403 events.topic_not_owned` |
| GET | `/v1/events/subscribe` | `?scope&spaceId&type&target` (repeatable) | SSE `event` frames | at-most-once, no replay |
| GET | `/v1/processes` | — | `{processes}` | in-memory view, staleness-swept |
| POST | `/v1/processes` | `{id, kind, title, scope, spaceId?, target?}` | `{subscribers}` | emits `process.started` |
| POST | `/v1/processes/:id/progress` | `{done?, total?, message?}` | `{subscribers}` | `{}` = heartbeat; `404 process.not_found` |
| POST | `/v1/processes/:id/finish` | `{status: done\|failed\|cancelled, error?}` | `{subscribers}` | `error` iff failed |
| POST | `/v1/processes/:id/cancel` | `{identity?}` | `{subscribers}` | `409 process.ambiguous` |

```bash
curl -X POST http://127.0.0.1:2046/v1/events \
  -H 'Content-Type: application/json' -d '{"type":"ui.open_object","scope":"device","data":{"spaceId":"'$SP'","objectId":"'$OBJ'"}}'
```

See [Event bus](../realtime/event-bus.html) and [Processes](../notifications/processes.html).

## Devices and push

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| GET | `/v1/devices` | — | `{devices, active: {slug: peerId}, self}` | election pre-resolved |
| POST | `/v1/devices/query` | snapshot body | `{records}` | raw `devices` rows |
| POST | `/v1/devices/query/subscribe` | snapshot body | SSE | |
| PUT | `/v1/devices/me` | `{name?, apps?}` | 204 | `"apps": {"slug": null}` uninstalls; `409 device.pruned` |
| POST | `/v1/devices/activate` | `{app, peerId?}` | 204 | claim the active role for the `peerId` device, or for this device; `400 request.invalid_field` (empty `peerId`), `404 device.not_found`, `409 device.app_not_installed`, `409 device.pruned` |
| POST | `/v1/devices/pair` | `{mode: display\|scan, payload?}` (+ header `X-Any-Control-Token` on managed) | 201 `{pairingId, mode, payload?, expiresAt}` | owner-only, loopback `Host` enforced; starts a holder [device pairing](../auth/pairing.html) session (`409 pair.disabled`, `409 pair.busy`, `429 pair.cooldown`) |
| GET | `/v1/devices/pair/:id` | — | `DevicePairSnapshot` | current holder pairing state (`payload` and `code` cleared once terminal); `404 pair.not_found` |
| GET | `/v1/devices/pair/:id/subscribe` | — | SSE (`ready`, `snapshot`, `closed`) | live holder pairing stream (`payload` and `code` omitted) |
| POST | `/v1/devices/pair/:id/confirm` | — | `{code}` | approves the connected joiner and mints the 6-digit code once (`404 pair.not_found`, `409 pair.invalid_state`) |
| DELETE | `/v1/devices/pair/:id` | — | 204 | cancels an active holder pairing session (idempotent; no-op once terminal — read `GET` after 204 when racing completion) |
| DELETE | `/v1/devices/:peerId` | — | 204 | sticky tombstone; `404 device.not_found`, `400 device.self_delete` |
| POST | `/v1/push/token` | `{platform: ios\|android, token}` | 204 | `409 push.disabled` without a push node |
| GET | `/v1/push/token` | — | `{registered, platform}` | local state |
| DELETE | `/v1/push/token` | — | 204 | |
| GET | `/v1/push/subscriptions` | — | `{subscriptions: [{spaceKey, topic}]}` | |

See [Devices](../auth/devices.html) and [Push](../notifications/push.html).

## Local store

Device-local, non-CRDT collections that never sync — query, modifiers, indexes and aggregation for scratch sets, ingest staging and per-device caches. Not an SDK dataset: no type, no `_ver`, no subscribe, not search-indexed, and a space-scoped collection outlives its space. Every route answers `409 local.disabled` when `local.enabled` is false.

| Method | Path | Body/params | Returns | Notes |
|---|---|---|---|---|
| GET | `/v1/local/meta` | — | `{stages, accumulators}` | the pipeline vocabulary |
| GET | `/v1/local/collections` | `?scope=account\|space&spaceId&count=true` | `{collections: [{scope, spaceId?, name, storageName, count?, indexes}]}` | `count` only with `count=true`; it reads every page of every listed collection |
| PUT | `/v1/local/collections` | `{scope, spaceId?, name, indexes?}` | 201 \| 200 `{collection, created}` | ensure; `400 local.bad_index` leaves nothing behind |
| DELETE | `/v1/local/collections` | `?scope&spaceId&name` | 204 | drop; no space pre-flight |
| POST | `/v1/local/insert` | `{coll, docs}` | `{ids}` | missing `id` minted; `409 local.duplicate_id`; ≤ 1000 docs (`400 local.too_many_docs`) |
| POST | `/v1/local/upsert` | `{coll, docs}` | `{ids}` | whole-document replace-or-insert |
| POST | `/v1/local/update` | `{coll, id, modifier, upsert?}` | `{modified, record}` | `404 local.doc_not_found` without `upsert` |
| POST | `/v1/local/delete` | `{coll, ids}` \| `{coll, filter}` | `{deleted}` | by filter is not atomic per call |
| POST | `/v1/local/get` | `{coll, id}` | `{record}` | `404 local.doc_not_found` |
| POST | `/v1/local/query` | `{coll, filter?, sort?, limit?, offset?, includeTotal?, projection?}` | `{records, total?, hasNext?}` | `limit` default 100, cap 1000 |
| POST | `/v1/local/aggregate` | `{coll, pipeline, groupLimit?, accumArrayLimit?, memoryLimitBytes?, explain?}` | `{records}` \| `{plan}` \| `{written}` | `$out` / `$merge` / `$lookup` name local collections by `storageName` only (`400 local.bad_sink_target`) |
| POST | `/v1/local/indexes` | `{coll, ensure?: [{name?, fields, unique?, sparse?}], drop?: [name]}` | `{indexes}` | |
| GET | `/v1/local/export` | `?scope=account\|space&spaceId&names=a,b` | `application/gzip` file | one consistent snapshot; a failure mid-stream aborts the connection; `names` needs a scope (`spaceId` implies `space`); omit `names` for all collections in the selection |
| POST | `/v1/local/import` | raw exported file | `{collections: [{scope, spaceId?, name, storageName, count, indexes}]}` | ensure indexes and upsert documents; body-limit exempt; `400 local.bad_export`, `400 local.bad_index` |

`coll` is `{scope: "account" | "space", spaceId?, name}`, `name` matching `^[a-z0-9][a-z0-9_-]{0,63}$` (`400 local.bad_name`). An op on a local storage collection never ensured is `404 local.collection_not_found`; a space-scoped write (ensure, insert, upsert, update, indexes, a pipeline's sink target) answers `404 space.not_found` / `409 space.deleted` for its space, while reads, delete, drop, list, export and import never check the space.

### Export and import local collections

Export is a manual copy of selected local collections, including their scope, space ID, names, indexes and documents. It does not export the account's CRDT data or file bytes. The file is a gzip-compressed anyenc value stream, with a manifest followed by each collection's documents; use `.anyenc.gz` as its extension. An empty selection or missing named collection returns `404 local.collection_not_found` before the file response starts.

With the account-scoped `scratch` collection the [CLI example](cli.html#local-store) creates, export it and import the same file back; `DEST` pointed at another authorized server copies it there:

```bash
SOURCE=http://127.0.0.1:2046
DEST=http://127.0.0.1:2046
curl --fail --get "$SOURCE/v1/local/export" \
  --data-urlencode 'scope=account' --data-urlencode 'names=scratch' \
  --output scratch.anyenc.gz &&
curl --fail -X POST "$DEST/v1/local/import" \
  -H 'Content-Type: application/gzip' --data-binary @scratch.anyenc.gz
```

The import response lists the resulting collections. For space-scoped traces, export with `scope=space`, `spaceId=<sourceSpaceId>` and `names=trace_runs,trace_records,trace_blobs`; the destination does not need that space to read the imported records.

Import overlays existing collections: matching IDs are replaced, new IDs are inserted, and documents absent from the file remain. Indexes are ensured; a same-name index with a different definition is `400 local.bad_index`. Re-importing an unchanged file leaves the same stored data. Import commits in chunks of 256 documents, so a failure can leave earlier collections and chunks committed. Invalid gzip, format/version, document sections or storage names return `400 local.bad_export`; `details.imported` is the number of fully completed collections, not a rollback guarantee.

> **Note.** Synced writes are not idempotent — each POST produces a new DAG change. The exceptions are `/upsert`, where the caller-supplied record id is the idempotency key, and the adopt-or-install routes (`…/bundles`, `/v1/catalog/:usecaseId/setup`), where a second call adopts. A list GET returns the whole list unless its section gives it a `limit`, and version history and `…/read-state/unread` page with an opaque `cursor`; query reads grow a window or page on a cursor ([Reading data](../database/reading-data.html#paging)).
