---
title: Errors
description: The one error envelope every non-2xx response uses, the HTTP status rules, and the full dotted error-code namespace.
order: 40
---
# Errors

Every error response from the any server — whatever the status code — has the same body, and every code is a dotted identifier you can switch on. Messages are safe to display; `details` carries only the identifiers you asked about, never secrets or internal paths.

## Shape

```json
{
  "error": {
    "code":    "space.not_found",
    "message": "space spc_xyz not found",
    "details": { "spaceId": "spc_xyz" }
  }
}
```

| Field | Meaning |
|---|---|
| `code` | machine-readable handle, `<section>.<fault>` |
| `message` | human-readable, display-safe |
| `details` | optional structured context — field names, ids, counts |

## HTTP status codes

| Status | When |
|---|---|
| 400 | validation error on body, path params or query string |
| 401 | `auth.required` — the server has no account booted yet; `token.invalid` — the token is missing, wrong or ended; `access.signature_rejected` — the invite service refused this account's signature |
| 403 | ownership gates (`auth.not_managed`, `shutdown.not_managed`, `control.forbidden`), a token that does not allow the call (`token.forbidden`), a foreign `Host` (`request.foreign_host`), a denied request for a key (`key_request.denied`) and one from a web page (`request.from_web_page`), author-only data rules (`chat.not_author`), guest, reader and removed-member writes (`space.read_only`), ACL roles (`acl.forbidden`), the role in the parent of a child space (`space.parent_permission_denied`), foreign topic namespaces |
| 404 | target not found (space, object, type, collection, record, version, route) |
| 405 | the surface is not available on the tech space (`space.unsupported`) |
| 409 | conflict — duplicate, precondition failed, not converged yet, feature disabled |
| 410 | the target is gone for good (`object.deleted`, `record.deleted`, `invite.revoked`) |
| 413 | history view too large; request body over the 1 MB limit; avatar upload over the 1 MiB cap (`account.icon_too_large`) |
| 415 | a body that is not `application/json` (`request.unsupported_media_type`); the avatar upload is not an accepted raster image (`account.icon_not_image`) |
| 429 | the invite service is throttling this client (`access.rate_limited`); too many tools wait for the user's answer (`key_request.too_many`); holder hit the wrong-code pairing cooldown (`pair.cooldown`) |
| 500 | unexpected engine or server failure (`internal`); the stack goes to the server log only — plus the typed `auth.device_key_corrupt`, `auth.network_pin_corrupt`, `sdk.store_corrupt`, `server.internal` |
| 501 | route registered for an SDK surface that is not implemented yet |
| 502 | the invite service is unreachable or answered unexpectedly (`access.unavailable`) |
| 503 | not ready — request cancelled, shutting down, the embedder is unreachable, or the any-sync network is out of reach for a call that needs its answer (`network.unreachable`) |
| 507 | the device has no disk space left (`storage.no_space`) |

Panics are converted to `500 internal` with a generic message.

## CLI exit codes

`0` success · `1` user error or 4xx · `2` server error (5xx, or a download, export or stream cut mid-transfer) · `3` cannot reach the server. See [CLI](cli.html).

## Code namespace

### Request, auth, account

| Code | Status | Meaning |
|---|---|---|
| `request.bad_json` | 400 | body is not valid JSON |
| `request.schema` | 400 | JSON shape does not match the endpoint schema |
| `request.missing_field` | 400 | a required field is absent — object create without `type` or `from`, a bundle body that declares nothing and has no `rootType` |
| `request.unknown_field` | 400 | a key outside the accepted set, at the top level or inside a nested draft (`details.fields`; `details.accepted` lists the top-level set) |
| `request.invalid_field` | 400 | a field value the endpoint refuses (bad identity, dataset outside an allowlist, …; `details.field`) |
| `request.bad` | 400 | a malformed request the framework or a query parameter check rejected |
| `request.not_found` | 404 | no route matches the path |
| `request.too_large` | 413 | body over the 1 MB limit |
| `request.unsupported_media_type` | 415 | a body whose `Content-Type` is missing or not `application/json` |
| `request.foreign_host` | 403 | the `Host` header names something else than `localhost` or a loopback IP, and the server requires tokens or the call is `POST /v1/tokens`, `POST /v1/keys`, `PUT /v1/keys/:id`, `PUT /v1/key-requests/:id`, `POST /v1/auth/derive`, `/v1/auth/pair/*` or `/v1/devices/pair/*` |
| `token.invalid` | 401 | the token is malformed, unknown or ended while an account is open, the signature of a [file link](../operations/security-model.html#file-links) is wrong, or no token was sent and the server requires one; it says nothing about the account ([who renews](../operations/security-model.html#requiring-tokens)) |
| `token.forbidden` | 403 | the token is valid and does not allow this operation; for a [key](../operations/security-model.html#keys-for-outside-tools) also another space, a write where it reads, or a bundle under `app:` that belongs to another app |
| `key.not_found` | 404 | no key of the open account has this id |
| `request.from_web_page` | 403 | a [request for a key](../operations/security-model.html#a-tool-asks-for-its-key) with an `Origin` header |
| `key_request.denied` | 403 | the user denied the tool's request for a key |
| `key_request.not_found` | 404 | the request for a key has ended, was answered or collected, or the secret is wrong |
| `key_request.too_many` | 429 | five requests for a key wait for the user's answer |
| `auth.required` | 401 | server unauthorized — `POST /v1/auth` first; also any call with a token the server does not know while no account is open, so a tool keeps its [key](../operations/security-model.html#keys-for-outside-tools) and tries again |
| `auth.login_pending` | 503 | a login waits for the account's first sync — follow `GET /v1/auth?wait=<revision>` |
| `auth.already_authorized` | 409 | `{}` while an account runs (a fresh account is never minted in place), or `DELETE /v1/auth/login` on an open account |
| `auth.login_not_discardable` | 409 | `DELETE /v1/auth/login`: the waiting login's dir may hold an account that was open (not a dir of its own: explicit wallet, data flat at the root; `login.json` unreadable; the device is in the account's registry, or the registry is unreadable); nothing is removed |
| `auth.not_managed` | 403 | standalone server: a different account on `POST /v1/auth`, `DELETE /v1/auth`, or `POST /v1/auth/pair/:id/claim` — switching means a restart |
| `auth.account_mismatch` | 409 | managed server runs another account; pass `replace: true` to switch |
| `auth.bad_mnemonic` | 400 | BIP-39 validation failed |
| `auth.bad_account_key` | 400 | `accountKey` is not a valid base64-encoded 32-byte Ed25519 seed |
| `auth.mnemonic_mismatch` | 409 | wallet on disk disagrees with the phrase/index |
| `auth.account_key_mismatch` | 409 | wallet on disk disagrees with the supplied `accountKey` |
| `auth.account_not_found` | 404 | `accountId` has no local wallet |
| `auth.account_in_use` | 409 | another process holds the account's instance lock (`details.pid` when known), or a request of its previous session in this process still holds its resources |
| `auth.passkey_required` | 400 | encrypted wallet; no or wrong passkey in the configured env var |
| `auth.device_key_corrupt` | 500 | managed: the account's cached `device.key` is unreadable; never re-minted silently — remove it to mint a new device identity |
| `auth.network_mismatch` | 409 | the account's data belongs to a different any-sync network than the server's config (`details.pinned`, `details.configured`) — use one data root per network |
| `auth.network_pin_corrupt` | 500 | the account's `network.json` is unreadable; it is never rewritten from config — remove it and start on the account's network |
| `control.forbidden` | 403 | managed server: control token (`X-Any-Control-Token`) missing or wrong |
| `shutdown.not_managed` | 403 | standalone server refuses `POST /v1/shutdown`; use `any stop` or a signal |
| `pair.disabled` | 409 | pairing is disabled (no relay URLs enabled for pairing; check `GET /v1/auth` → `capabilities.pair`) |
| `pair.busy` | 409 / snapshot | another pairing session is active in this role, or the peer session is already claimed |
| `pair.not_found` | 404 | unknown pairing session id |
| `pair.bad_payload` | 400 | invalid `ANYPAIR1` pairing token or relay URL not in configured `p2p.global.relayUrls` |
| `pair.wrong_role` | 400 | scanned pairing token carries the same role as this device |
| `pair.bad_code` | 400 | verification code is not 6 ASCII digits |
| `pair.invalid_state` | 409 | pairing action is not valid in the session's current state |
| `pair.already_claimed` | 409 | `POST /v1/auth/pair/:id/claim` was already called for this session |
| `pair.cooldown` | 429 | holder hit the wrong-code cooldown on `POST /v1/devices/pair` (`Retry-After` header and `details.retryAfterSeconds`) |
| `pair.relay_unreachable` | 503 / snapshot | no pairing relay could be reached |
| `pair.peer_disconnected` | 503 / snapshot | peer disconnected before pairing finished |
| `pair.expired` | 409 / snapshot | pairing session deadline elapsed |
| `pair.rejected` | 409 / snapshot | pairing cancelled locally or rejected by the peer |
| `pair.wrong_code` | 400 / snapshot | 6-digit CPace verification failed |
| `pair.network_mismatch` | snapshot | offered account belongs to another network than this server's nodeconf or `network.json` pin |
| `pair.bad_offer` | snapshot | invalid or tampered signed account offer |
| `pair.grant_unconfirmed` | snapshot | account seed was already sent (`keySent: true`), but the joining device did not confirm boot |
| `pair.protocol_error` | 400 / snapshot | pairing wire protocol violation |
| `pair.boot_failed` | snapshot | standalone joiner failed to boot after receiving the seed (a terminal snapshot may also carry boot codes such as `storage.no_space`, `auth.already_authorized`, `auth.account_in_use`, `auth.account_key_mismatch`, `auth.network_mismatch`, `auth.network_pin_corrupt`, `auth.passkey_required`, `sdk.crdt_version_newer`, `sdk.store_corrupt`) |
| `identity.not_found` | 404 | the identities directory has never seen this identity |
| `identity.icon_not_found` | 404 | no usable avatar for this identity: unknown, its profile names none, or the object is over the avatar cap |
| `account.icon_not_found` | 404 | `GET /v1/account/icon` with no avatar set |
| `account.icon_too_large` | 413 | the avatar upload is over 1 MiB |
| `account.icon_not_image` | 415 | the avatar upload is not a PNG, JPEG, GIF, WebP, AVIF, HEIC, HEIF, BMP, ICO, TIFF or JXL image by signature (SVG refused) |
| `account.plan_required` | 409 | a sync plan is required to write to the network: `retry-push` (with `refusal` unchanged), and ACL, invite, guest-key and member-join writes |
| `account.deletion_pending` | 409 | `POST /v1/account/deletion` while a deletion is already pending; `retry-push` of a child space while the deletion state this device keeps reads pending |
| `account.deletion_not_pending` | 409 | `DELETE /v1/account/deletion` with no deletion pending |
| `account.deleted` | 409 | a deletion request or revert once the network has deleted the account's data; `retry-push` of a child space when the coordinator accepts no space of the account and the deletion state this device keeps does not read pending |
| `account.not_on_network` | 409 | a deletion request or revert for an account the network has never registered |
| `account.network_unavailable` | 503 | the network did not complete a deletion request or revert |
| `access.disabled` | 409 | `POST /v1/account/access-code` with no `access.redeemUrl` configured |
| `access.request_rejected` | 400 | the invite service refused the request (`details.code`) |
| `access.signature_rejected` | 401 | the invite service could not verify this account's signature |
| `access.code_not_found` | 404 | unknown invite code |
| `access.code_unusable` | 409 | disabled, expired or exhausted code (`details.code`) |
| `access.rate_limited` | 429 | the invite service is throttling this client |
| `access.unavailable` | 502 | the invite service is unreachable or answered unexpectedly |

### Spaces, members, invites

| Code | Status | Meaning |
|---|---|---|
| `space.not_found` | 404 | unknown space id; on `GET …/children` and the `/v1/children/:childId` routes, a space the coordinator does not know (`GET …/children` answers `space.not_pushed` for one the account holds as active) |
| `space.not_accepted` | 409 | join pending approval; space not materialized |
| `space.not_available` | 409 | the space is known but does not open on this device: its local storage fails to open, or its pull from the nodes fails (`details.spaceId`); not permanent — retry on a user action or a space-list update, not in a loop |
| `space.deleted` | 409 | the row is a tombstone; a space another account owns can be joined again via `POST /v1/spaces/join`; on `GET …/children` and the `/v1/children/:childId` routes, a space the coordinator holds as deleted or in deletion |
| `space.join_not_pending` | 409 | `POST …/acl/cancel-join` with nothing to withdraw: the row is not `joining`, or the owner already accepted (the row settles to `active` on its own) |
| `space.derived_exists` | 409 | create with an `anySpaceType` the account's derived space serves, on a device that holds that space; `details.spaceId` names it |
| `space.derived_undeletable` | 409 | derived spaces are permanent |
| `space.derived_unshareable` | 409 | invite create, guest key or direct add on a derived space: it belongs to its account alone |
| `space.not_invite_pending` | 409 | invite accept on a row not awaiting approval |
| `space.not_a_member` | 409 | invite accept by an account the space's ACL has removed since the add; the row turns `deleted` |
| `space.already_member` | 409 | `POST /v1/spaces/join` by an active member, or with a guest token for a space this account tracks outside guest mode; `details.spaceId` names it |
| `space.read_only` | 403 | a guest, a reader or a removed member tried to write |
| `space.unsupported` | 405 | the surface is not available on the tech space (object and type lifecycle, members, files, chat, editor, history, search, shared-dataset reads, metadata, settings, non-bundle writes, catalog setup) |
| `space.has_children` | 409 | `DELETE` of an organization that still has [child spaces](../collaboration/child-spaces.html); nothing is deleted. `details.childSpaceId` names a child that is in the account's own space list, and is absent when the list holds none: remove a child the children list does not show with `DELETE /v1/spaces/:spaceId`, and delete the organization again. Also `POST /v1/account/deletion` while a space the account owns holds a child space of another account, with no details; nothing is changed: delete those children, or hand their organizations to another owner, then ask again |
| `space.parent_not_available` | 409 | the parent of a child space is not on the network yet: the coordinator does not know it, or cannot read its ACL; also the account's own parent, or one this device does not store, when the nodes answer that they do not hold it yet, and `GET …/children` of a parent whose ACL has not reached the network yet; add, accept, ownership and join on a child, and the `/v1/children/:childId` removal, ownership change and delete, while the coordinator cannot read the ACL of the parent. Passes by itself: wait, or `retry-push` |
| `space.parent_deleted` | 409 | the parent of a child space is deleted, or its deletion is under way: `retry-push`, invite create, direct add and `GET …/children` on a child refused for it; the `/v1/children/:childId` removal, ownership change and delete; add, accept, ownership and join on a child. Does not pass by itself, and only `retry-push` asks again: remove the child, keep it as a local space, or retry once the parent's owner has taken the deletion back |
| `space.parent_invalid` | 409 | the space named as a parent is not an organization: a space of type `any.space` or of any other type, a child, a derived, a one-to-one or the tech space |
| `space.parent_permission_denied` | 403 | the network does not accept the operation on the child from this account: its role in the parent is too low, and on an ownership change or a delete it is not the child's own owner either; also an admin of the parent removing an account that is an admin or the owner of the parent, and `POST /v1/spaces` with a `parentSpaceId` whose live ACL (when loaded) or row shows the account's role below `writer`, which creates nothing |
| `space.child_limit_reached` | 409 | the owner of the parent space is at its child-spaces limit |
| `space.not_child` | 409 | a child-space operation on a space the account's list shows has no parent; `DELETE /v1/children/:childId` also on an active top-level space of another account, an organization included |
| `space.not_stored` | 409 | `POST …/retry-push` on a device that holds no copy of the space |
| `space.not_pushed` | 409 | invite create, guest key or direct add by the owner of a space the coordinator does not know yet: the first push of the account's own space has not landed within the call's 20-second wait. The reply carries `Retry-After: 30`, the seconds between two tries of the push; repeat the call after that time. Also `GET …/children`, at once and with no `Retry-After`, for a parent the account created a moment ago; a refused child answers the code of its refusal |
| `members.not_found` | 404 | unknown member identity in this space, on a read or on an ACL removal, permission change or ownership change; a removal also of an account removed already, so a repeated removal reads as done, or of a pending joiner: decline its request instead |
| `acl.forbidden` | 403 | the caller's role does not allow this ACL operation (minting an invite and a direct add take an admin or the owner; giving the `admin` role, and changing or removing an admin, take the owner) |
| `acl.limit_reached` | 409 | the coordinator refuses for the space owner's plan: shared spaces on the first share of a space (invite create, guest key, direct add), or the space's readers or writers (accept, change permissions, direct add, guest key). A plan that allows at most one reader and one writer refuses every record that lets an account in, whatever role it leaves the account with: an accept, a direct add, the guest key, an invite create, and a new request of the joiner's `POST /v1/spaces/join`, which writes no row; a join whose request stands on the ACL already posts nothing and answers `202`. It takes removals, read-key changes, ownership changes and `cancel-join`. Also the network's limit of spaces for one account at the push of a [child space](../collaboration/child-spaces.html#a-refused-child): `retry-push` of a child refused with `space_limit_reached`, and invite create, direct add and the children list on that child |
| `acl.record_not_found` | 404 | the ACL record named (a join request) does not exist |
| `acl.already_member` | 409 | a direct add names an account with a role in the space in this device's copy of the ACL: the caller, a member, an account whose direct-add invite is pending or declined. The whole batch is refused: nobody of it is added, nothing is sent and no member is notified again. Answered before any network request |
| `acl.not_parent_member` | 409 | only a member of the parent space becomes a member of a child space, or its owner: a direct add of an account outside the parent (nobody of the batch is added), an accept of a joiner who left the parent after asking, a join request of an account outside the parent (no row is written), and an ownership change, on the child or under `/v1/children/:childId`, to a new owner outside the parent |
| `acl.no_guest_role` | 409 | an organization and its [child spaces](../collaboration/child-spaces.html#no-guest-role) have no guest role: the guest key routes always, and a direct add, a permission change or an accept that names `guest`; for any caller, with nothing sent. A [refused child](../collaboration/child-spaces.html#a-refused-child) answers it on a device that stores the child: on any other device the guest key routes and a direct add at `guest` answer the code of its refusal |
| `acl.space_deleted` | 409 | the network refuses an ACL change for a space it holds as deleted or in pending deletion: its owner [requested the deletion of their account](../auth/accounts.html#deleting-the-account-from-the-network), or the space is deleted on the network |
| `invite.invalid` | 400 | invite token malformed or not decodable as an invite |
| `invite.not_found` | 404 | unknown or revoked invite record |
| `invite.duplicate` | 409 | this device's copy of the ACL holds the space's invite: a space holds one, and a mint replaces nothing. A mint fails when another invite reaches the ACL while it runs, or has not reached this device yet, and is safe to repeat: it then answers this code |
| `invite.revoked` | 410 | join by a non-member with an invite the space no longer holds: revoked, replaced or never minted |
| `guest_key.not_found` | 404 | revoke with no active guest key |

### Objects, bundles, catalog

| Code | Status | Meaning |
|---|---|---|
| `object.not_found` | 404 | object unknown or deleted in this space |
| `object.no_read_key` | 409 | the object holds a change encrypted with a read key this device does not have, on a read, a write or a history call; not permanent: the object opens once the key syncs |
| `object.deleted` | 410 | an id naming a deleted object, type or collection — distinct from never-existed: `GET` or `DELETE …/objects/:objectId`, the `…/types/:typeId` and `…/collections/:collectionId` routes, a type or collection id on the membership `POST`s, `from` / `type` / `collections` on `POST …/objects`, a bundle's root or child, a file attach |
| `object.derived_undeletable` | 409 | `DELETE` on a derived object (a bundle root installed with `derived: true`, such as the general chat), or `DELETE …/bundles/:bundleId` on a derived install |
| `object.id_required` | 400 | the object id is a serialized nil (`"None"`, `"null"`, `"undefined"`) |
| `object.ambiguous_id` | 409 | a short object id matches several objects in the space (`details.shortId`, `details.candidates`: at most 10 `{id, name}`); nothing is executed, retry with a longer id |
| `record.deleted` | 410 | a write addressed a tombstoned record; the id is burned for good |
| `record.wrong_object` | 400 | a `modify` or `delete-records` on a shared dataset names a record of another object — a record id is the plain id or the `<objectId>/<recordId>` of the request's own `objectId`, and a plain id never holds `/` (`details.objectId`, `details.dataset`) |
| `bundle.not_found` | 404 | no live install for the bundle id in this space; on uninstall, a bundle never registered |
| `bundle.not_ready` | 409 | the space's registry has not reached this device, or the winner's tree is not local yet — retry |
| `bundle.loser_not_ready` | 409 | resolve: losing root not fully synced / grace period not elapsed; uninstall: a loser's tree not local, nothing deleted — retry |
| `bundle.not_loser` | 409 | resolve targeted the winner or an unclaimed root |
| `bundle.reserved` | 409 | a client ensure with an id under the server's `system:` prefix |
| `catalog.not_found` | 404 | no usecase with that id in the catalog (`details.usecaseId`) |

### Datasets, filters, upsert

| Code | Status | Meaning |
|---|---|---|
| `dataset.unknown` | 400 | a record write names a storage collection the space does not serve as a records dataset (a module's own is never upsertable); a per-object read (`…/query[/subscribe]`, `…/aggregate`) on an object the space has names a storage collection the space does not have |
| `dataset.not_declared` | 400 | a write into a storage collection the object's type does not declare — set the declaring type first (collections declare no datasets); also a property value written under an owner the object does not have — set that type or file that collection first |
| `dataset.not_shared` | 400 | a read across objects (`…/datasets/query[/subscribe]`, `…/datasets/aggregate`) names a dataset that is not declared `shared`, or one the space does not hold (`details.dataset`); read it per object through `…/query` |
| `dataset.undeletable` | 409 | a record delete (`delete-records`, or a delete op in `modify`) on a dataset declared `deleteBy: none` (`details.dataset`, `details.objectId`): the dataset refuses record deletes; nothing was written and every record stays live |
| `dataset.not_found` | 404 | the editor route's `:collection` is not an editor storage collection in this space |
| `dataset.validation` | 400 | schema or handler rejected the ops |
| `dataset.key_conflict` | 409 | a part or dataset with this key already exists on the type (`details.key`) |
| `dataset.module_unknown` | 400 | the dataset names a module the server does not compile in |
| `dataset.module_owned` | 409 | fields or an index declared on a module-served dataset |
| `dataset.module_reserved` | 400 | a part, dataset or bundle draft names a module reserved to the server's own installs (no shipped module is) |
| `dataset.decl_invalid` | 400 | malformed part, dataset or index declaration — including a non-dynamic `records` dataset without fields, `shared` on a module dataset, a ninth index, and removing the last field of a non-dynamic dataset or a field a declared index names |
| `dataset.immutable` | 400 | PATCH of a pinned part, definition or field path (`details.path`) |
| `upsert.requires_user_ids` | 400 | dataset not declared `idRule: user` |
| `upsert.immutable_field` / `upsert.not_author` / `upsert.record_deleted` / `upsert.rejected` | 200 | per-record codes inside `rejections[]` — never HTTP errors |
| `filter.unknown_operator` | 400 | operator outside the grammar (`details.operator`, `details.path`) |
| `filter.invalid` | 400 | any other filter-grammar violation |
| `aggregate.bad_pipeline` | 400 | unparseable pipeline, unknown stage, or `$text`/vector outside the pushdown prefix |
| `aggregate.limit_exceeded` | 400 | a blocking-stage bound blew (`details.limit`: `group` \| `accumArray` \| `memory`) |

### Types, collections and properties

| Code | Status | Meaning |
|---|---|---|
| `type.not_found` | 404 | unknown typeId (400 inside a bundle ensure) |
| `type.not_a_type` | 400 | a `…/types` route, or `POST …/properties/:objectId/type/:typeId`, names a user **collection** (`details.collectionId`) — use the `…/collections` routes. A registered collection id (`miniapp`, `bin`, `template`) answers `404 type.not_found` |
| `type.xkey_required` | 400 | a type or a collection created without an `xKey` |
| `type.xkey_conflict` | 409 | `xKey` collides with an existing type's or collection's xKey or id (`details.xKey`, `details.existingTypeId` or `details.existingCollectionId`) — the two surfaces share one handle namespace; on type and collection create, a bundle install or adopt and an `xkey` change also a handle the usecase catalog declares (`details.catalogBundleId`, `details.usecase`); also raised by a bundle or catalog install whose handle a type or collection holds |
| `type.registered` | 400 | add/patch/remove a property, part or dataset, or PATCH or DELETE the type, on a built-in or registered type; also a column write on a registered built-in collection |
| `type.reserved_carrier` | 400 | object create, `POST …/type/:typeId` or an `any.type` op names a type only its own root may carry — one declaring a reserved module (`details.typeId`) |
| `collection.not_found` | 404 | unknown collectionId (400 inside a bundle ensure) |
| `collection.not_a_collection` | 400 | a `…/collections` route, or `POST …/properties/:objectId/collections/:collectionId`, names a user **type** (`details.typeId`). A registered type id (`page`, `dataview`) answers `404 collection.not_found` |
| `collection.registered` | 400 | PATCH the metadata of a registered built-in collection (`miniapp`, `bin`, `template`), DELETE it or the meta row `collection`, or pass one as `parentId` |
| `collection.cycle` | 409 | `collection.parentId` (on collection create, PATCH, properties set, or modify) introduces a cycle in the collection hierarchy |
| `collection.depth_exceeded` | 400 | `collection.parentId` (on collection create, PATCH, properties set, or modify) exceeds the 16-ancestor depth cap |
| `collection.limit_exceeded` | 400 | an object membership write (object create, attach collection, bundle `rootCollections`, or modify on `any.directCollections`) exceeds the 64-direct-collection cap |
| `template.type_mismatch` | 400 | `POST …/objects` with `from` and a `type` that is not the source's (`details.from`, `details.type`) — a copy keeps the source's type; omit `type` |
| `template.record_refused` | 409 | `POST …/objects` with `from`: a record of the source no longer passes its dataset's create rules, or a handler rejects it at apply (`details.from`); the half copy is deleted — repair the source |
| `membership.wrong_slot` | 400 | a raw `…/modify` write put a known collection id in `any.type` or a known type id in `any.directCollections` |
| `membership.type_required` | 400 | a raw write cleared `any.type`; every object has exactly one type |
| `membership.meta_type` | 400 | a write set a meta id (`any`, `type`, `collection`, `spaceIndex`) as `any.type`, or as `collection.parentId` (on collection create, PATCH, properties set, or modify); also `POST …/objects` whose `from` names a definition's own row |
| `property.not_found` | 400 | a value write names a property the owner — the object's type or one of its collections — does not declare |
| `property.kind_mismatch` | 400 | write violated the immutable kind |
| `property.xkey_conflict` | 409 | another property of the same type or collection holds this `xKey` (`details.xKey`, `details.existingPropId`) |
| `property.immutable` | 400 | PATCH of a pinned path — `kind`, `scope`, `items`, `properties` (`details.path`) |
| `property.format_invalid` | 400 | descriptor vocabulary problem on create/PATCH: slug does not fit the kind, reserved slug or key (`tags`, `validate`, `compute`), unparseable `relation.filter` |
| `property.format_violation` | 400 | a value violated its descriptor's current slug (`details.propId`, `format` = the slug, `reason`) |

### Chat, editor, history

| Code | Status | Meaning |
|---|---|---|
| `chat.text_required` | 400 | send with no text, attachments or control; edit without `text`, or leaving neither text nor attachments |
| `chat.text_too_long` | 400 | text over 32 KiB (`details.max_bytes`, `got_bytes`) |
| `chat.reply_id_invalid` | 400 | `replyToMessageId` over 256 bytes |
| `chat.agent_invalid` | 400 | malformed `agent` group |
| `chat.attachments_invalid` | 400 | malformed `attachments` map |
| `chat.context_invalid` | 400 | malformed `context` |
| `chat.control_invalid` | 400 | malformed `control` |
| `chat.emoji_invalid` | 400 | reaction emoji empty or over 64 bytes |
| `chat.not_author` | 403 | edit/delete of someone else's message |
| `chat.not_found` | 404 | unknown message id |
| `blocks.type_required` | 400 | block create without a `type` |
| `blocks.not_found` | 404 | unknown block id |
| `markdown.no_match` | 400 | `edits[i].oldText` not in the current rendering (`details.editIndex`) |
| `markdown.ambiguous_match` | 400 | `oldText` occurs more than once without `replaceAll` (`details.occurrences`) |
| `markdown.overlapping_edits` | 400 | two edits matched intersecting text (`details.editIndices`) |
| `markdown.block_too_large` | 400 | a block's text is over the per-block cap on a markdown write; nothing written (`details.blockIndex`, `details.gotBytes`, `details.maxBytes`) |
| `markdown.conflict` | 409 | a markdown `PUT` whose `ifVersion` the document moved past; nothing written (`details.content`, `details.version`) |
| `history.version_not_found` | 404 | unknown version, or not in this object's DAG |
| `history.view_too_large` | 413 | narrow with `dataset` / `recordId` |
| `history.truncated` | 404 | reserved — the causal past is not on this device |

### Files, devices, push

| Code | Status | Meaning |
|---|---|---|
| `file.not_found` | 404 | unknown fileId/objectId, or files query before the first attach |
| `file.not_durable` | 409 | offload refused: local bytes are the only copy |
| `file.not_available` | 409 | content not local and not fetchable yet, or the network is unreachable — retry |
| `file.variant_invalid` | 400 | variant/variantOf pairing broken |
| `device.not_found` | 404 | peer id not in this device's registry (pruned, unknown, or not synced here yet) |
| `device.app_not_installed` | 409 | `activate` for a device whose row doesn't carry the app |
| `device.self_delete` | 400 | refusing to prune this server's own row |
| `device.pruned` | 409 | this device was pruned: `PUT /me` is absorbed by the sticky tombstone, `activate` is refused |
| `push.disabled` | 409 | no push node configured |

### Local store

| Code | Status | Meaning |
|---|---|---|
| `local.disabled` | 409 | `local.enabled: false`; existing collections stay on disk |
| `local.collection_not_found` | 404 | local storage collection not ensured yet, or already dropped |
| `local.doc_not_found` | 404 | get, or update without `upsert`, of an unknown id |
| `local.duplicate_id` | 409 | insert of an id that already exists |
| `local.unique_violation` | 409 | a unique index rejected the write |
| `local.too_many_docs` | 400 | insert/upsert over 1000 docs in one request (`details.max`, `got`) |
| `local.bad_name` | 400 | scope, spaceId or name failed validation |
| `local.bad_index` | 400 | an index was rejected (same name, different definition; invalid name), including during import |
| `local.bad_export` | 400 | import file has invalid gzip, format/version, document sections or storage names; `details.imported` counts fully completed collections; earlier chunks may remain committed |
| `local.bad_filter` / `local.bad_sort` / `local.bad_modifier` | 400 | the filter, sort or modifier did not parse (a sort must be an array of strings) |
| `local.bad_pipeline` | 400 | unparseable pipeline, a sink into the aggregated storage collection, a sink result without `id`, `$lookup` from another one |
| `local.bad_sink_target` | 400 | `$out` / `$merge into` / `$lookup from` names a storage collection outside the local store |
| `local.limit_exceeded` | 400 | a blocking-stage bound blew (`details.limit`) |

### Events, processes, search

| Code | Status | Meaning |
|---|---|---|
| `events.payload_too_large` | 400 | `data` exceeds 64 KiB |
| `events.no_read_key` | 409 | network-scope event in a space without a read key |
| `events.too_many_patterns` | 409 | the space's 100-pattern pub/sub budget is exhausted |
| `events.topic_not_owned` | 403 | type maps into another account's self-owned topic namespace |
| `process.not_found` | 404 | progress/finish/cancel on a process not live under this account |
| `process.ambiguous` | 409 | several publishers run the same id (`details.identities`) |
| `index.disabled` | 409 | search index turned off (`index.enabled: false`); also the link and backlink reads |
| `index.no_embedder` | 400 | `mode: vector` without an embedder |
| `index.embedder_unavailable` | 503 | embedder configured but unreachable or over the query budget — retryable — or answering at another dimension than the index, until it is rebuilt |
| `index.not_ready` | 503 | the space's full-text index is being rewritten in place or not created yet — retryable (`details.spaceId`; `index.fts_upgrade.<spaceId>` on the process view) |
| `search.bad_mode` | 400 | mode not `hybrid` \| `fts` \| `vector` \| `title` |
| `search.bad_scope` | 400 | scope not a valid slug (`[a-z0-9_-]`, max 64) |

### Engine and server

| Code | Status | Meaning |
|---|---|---|
| `sdk.not_implemented` | 501 | placeholder route (sync-status peers) |
| `sdk.not_found` | 404 | the engine reports no such target (unknown object, property or definition) |
| `sdk.crdt_version_newer` | 409 | data was written by a newer release: either the account's data version is ahead (`details.stored` > `details.supported`: booting refuses, a running server turns read-only account-wide; `GET /v1/health` → `crdtVersion`), or one space contains newer-version changes (`details.scope: "space"`, `details.spaceId`, `SpaceInfo.upgradeRequired: true`: only that space is read-only until upgraded) |
| `sdk.store_corrupt` | 500 | the account's SDK store `sdk.db` has a broken header or a page that fails its checksum while opening (in the quick check on a dirty open or a later read); booting it refuses and it is never repaired in place — remove `sdk.db` and the files named after it from the account's `sdk/` dir and boot again: the SDK replays the synced trees into a fresh one; what lived only in `sdk.db` is lost: the local store, local-scope values and the files bookkeeping (durable files download again, files not yet durable are gone) |
| `storage.no_space` | 507 | the device has no disk space left — `POST /v1/auth` could not create the account dir, write the device key or open a store; free space and retry |
| `network.unreachable` | 503 | a call that needs an answer from the any-sync network reached no coordinator or node: the child-space routes, with nothing changed; on `retry-push` also a node that gave no answer about the child's own parent. Also `DELETE` of an organization the account owns, or whose owner this device does not know, when the coordinator gave no answer that settles the delete: nothing is written on this device, and the deletion can be pending on the network when the coordinator took it and its answer was lost. Repeat the call: `204` says the delete is done, by this call or the one before, and another `503` that the coordinator still gave no answer. Also an ACL operation, a join, a cancel join or the delete of a joining space the network could not take; an ACL write may have landed, so read the state before retrying it |
| `server.unavailable` | 503 | request cancelled / server shutting down; invite create, guest key or direct add, past the wait for the space's first push, when a request that publishes the record is not answered within 30 seconds or the call does not end within its one minute (the record may stand). A logout or a shutdown does not cancel such a call, and its reply can be lost |
| `server.shutting_down` | 503 | server is shutting down (`POST /v1/auth`, `POST /v1/auth/pair`, `POST /v1/devices/pair`) |
| `server.internal` | 500 | the embedded usecase catalog failed to compile — on the catalog routes and on every write the catalog handles gate (type and collection create, a bundle install, an `xkey` rename) |
| `internal` | 500 | catch-all |

> **Note.** `/modify` and `/aggregate` bodies hand their op and stage vocabularies straight to the engine, so unknown top-level keys there are dropped rather than rejected. Every other strict endpoint is listed with `additionalProperties: false` in `GET /v1/openapi.json`.

`make catalog-validate` reports catalog problems offline with their own codes — `catalog.bad_yaml`, `unknown_field`, `bad_id`, `duplicate`, `missing`, `bad_field`, `unknown_usecase`, `cycle`, `broken_link`, `bad_miniapp` — one `<source>: <path>: <code>: <message>` line each; they never appear on the wire.
