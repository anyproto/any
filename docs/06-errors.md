# Errors

## Shape

Every error response — regardless of status code — has the same body:

```json
{
  "error": {
    "code":    "space.not_found",
    "message": "space spc_xyz not found",
    "details": { /* optional, structured key-value context */ }
  }
}
```

- `code` — machine-readable handle.
- `message` — human-readable. Safe to display directly.
- `details` — optional, structured context (field names, ids, counts).
  Never secrets or internal paths.

## HTTP status codes

| Status | When                                                           |
|--------|----------------------------------------------------------------|
| 400    | Validation error on request body / path params / query string  |
| 401    | `auth.required` — no account booted; `token.invalid` — no valid token where one is needed; `access.signature_rejected` from the invite service |
| 403    | Token rules, ownership gates and permission rules (below)      |
| 404    | Target not found (space, object, type, record, route)          |
| 405    | Route not available on the tech space (`space.unsupported`)    |
| 409    | Conflict (duplicate, precondition failed, state not ready)     |
| 410    | Deleted for good (`object.deleted`, `record.deleted`, `invite.revoked`) |
| 413    | Body over the 1 MB cap (`request.too_large`; file attach, the avatar upload and the local store import are exempt), `account.icon_too_large`, or `history.view_too_large` |
| 415    | `request.unsupported_media_type` — a body that is not `application/json`; `account.icon_not_image` — the avatar upload is not one of the accepted image formats (by signature; SVG refused) |
| 429    | `access.rate_limited`, `key_request.too_many`, `pair.cooldown` |
| 500    | Internal error — unexpected SDK or server failure; typed: `auth.device_key_corrupt`, `auth.network_pin_corrupt`, `sdk.store_corrupt`, `server.internal` |
| 501    | `sdk.not_implemented` — `GET …/sync-status/peers` |
| 502    | `access.unavailable`                                           |
| 503    | Request cancelled or the engine tearing down (`server.unavailable`, `server.shutting_down`); embedder unreachable (`index.embedder_unavailable`); the any-sync network out of reach for a call that needs its answer (`network.unreachable`, `account.network_unavailable`); a login waits for the account's first sync (`auth.login_pending`); pairing relay/peer unreachable (`pair.relay_unreachable`, `pair.peer_disconnected`) |
| 507    | `storage.no_space` — the device has no disk space left (`POST /v1/auth`) |

Two 401s of the server itself, and a client must tell them apart:
`auth.required` — no account is booted yet (`03-api.md` § Auth), so a
token the server does not know cannot be checked either, and
`token.invalid` — the call has no valid token, which is no reason for a
sign-in screen (`32-local-auth.md`). 403 covers what a valid caller may not
do: the token rules (`token.forbidden`, `request.foreign_host`),
permission rules
(`chat.not_author`, `acl.forbidden`, `space.read_only`,
`space.parent_permission_denied`, `events.topic_not_owned`) and the **ownership gates** of `02-server.md`
§ Modes: an operation the server's mode refuses (`auth.not_managed`,
`shutdown.not_managed`) or a managed control operation without the
host's token (`control.forbidden`).

Handler errors and recovered panics log at `error` on the server
(panics with their stack). Clients receive the sanitized body only.
An unclassified error and `space.not_available` also log `errorKind`: the
error's types, sentinels and errno or SQLite codes, outermost first,
joined by `/` (`space.ErrSpaceNotAvailable/sqlite:SQLITE_NOTADB`). It
holds no error text, so it carries no paths or user data.

## Error code namespace

Dotted identifiers grouped by area:

```
request.bad_json                 # 400 — request body is not valid JSON; message names what failed to parse and the expected field set
request.schema                   # 400 — JSON shape doesn't match endpoint schema
request.missing_field            # 400 — required field absent
request.invalid_field            # 400 — a field is present but out of range / malformed, or does not apply to the request's mode (details.field names it)
request.unknown_field            # 400 — a body key outside the endpoint's accepted set, at the top level or inside a nested draft (details.fields; details.accepted lists the top-level set); message enumerates the accepted fields and, where one exists, the right home for the value (e.g. object properties → initialProperties, type properties → POST …/types/:typeId/properties). The strict endpoints are the ones whose request schemas carry additionalProperties: false in /v1/openapi.json.
request.bad                      # 400 — rejected by the HTTP layer before a handler ran
request.not_found                # 404 — no such route
request.too_large                # 413 — body over the 1 MB cap
request.unsupported_media_type   # 415 — a body whose Content-Type is missing or not application/json (file attach, the avatar upload and the local-store import take raw bodies)

request.foreign_host             # 403 — the Host header names something else than localhost or a loopback IP, and the server requires tokens or the call is POST /v1/tokens, POST /v1/keys, PUT /v1/keys/:id, PUT /v1/key-requests/:id, POST /v1/auth/derive, /v1/auth/pair/* or /v1/devices/pair/*

token.invalid                    # 401 — the token is malformed, unknown or ended, or the signature of a file link is wrong (while no account is open that is auth.required), or none was sent and this server requires one; the caller's host decides about a new token (`32-local-auth.md`), never ask for a sign-in
token.forbidden                  # 403 — the token is valid and does not allow this operation: an owner's operation, or for a key another space, a write where it reads, a bundle under "app:" of another app, a route it never opens; a route without an access rule is a 404, not this
key.not_found                    # 404 — no key of the open account has this id
request.from_web_page            # 403 — POST /v1/key-requests with an Origin header: a web page cannot ask for a key
key_request.denied               # 403 — collect: the user denied the request for a key
key_request.not_found            # 404 — the request has ended, was answered (PUT) or collected, or the secret is wrong; one answer for all of them
key_request.too_many             # 429 — POST /v1/key-requests while 5 requests wait for the user's answer

auth.required                    # 401 — server unauthorized; POST /v1/auth first. Also any call with a token the server does not know while no account is open: it may be a key, so a tool keeps it and tries again (`32-local-auth.md` § Keys)
auth.login_pending               # 503 — a login waits for the account's first sync; follow GET /v1/auth?wait=<revision>
auth.already_authorized          # 409 — `{}` while an account runs (a fresh account is never minted in place), or DELETE /v1/auth/login on an open account
auth.login_not_discardable       # 409 — DELETE /v1/auth/login: the waiting login's dir may hold an account that was open (not a dir of its own: explicit wallet, data flat at the root; login.json unreadable; the device is in the account's registry, or the registry is unreadable); nothing is removed
auth.not_managed                 # 403 — standalone server: a different account on POST /v1/auth, DELETE /v1/auth, or POST /v1/auth/pair/:id/claim
auth.account_mismatch            # 409 — managed server runs another account; pass replace:true to switch
auth.bad_mnemonic                # 400 — BIP-39 validation failed
auth.bad_account_key             # 400 — accountKey is not a valid base64-encoded 32-byte Ed25519 seed
auth.mnemonic_mismatch           # 409 — wallet on disk disagrees with the phrase/index
auth.account_key_mismatch        # 409 — wallet on disk disagrees with the supplied accountKey
auth.account_not_found           # 404 — accountId has no local wallet
auth.account_in_use              # 409 — another process holds the account's instance lock (details.pid), or a request of its previous session in this process still holds its resources
auth.passkey_required            # 400 — wallet encrypted; no or wrong passkey in the configured env
auth.device_key_corrupt          # 500 — managed: the account's cached device.key is unreadable; never re-minted silently — remove it to mint a new device identity
auth.network_mismatch            # 409 — the account's data belongs to another any-sync network than the server's config (details.pinned, details.configured); one data root per network
auth.network_pin_corrupt         # 500 — the account's network.json is unreadable; never rewritten from config — remove it and start on the account's network
control.forbidden                # 403 — managed server: control token (X-Any-Control-Token) missing or wrong
shutdown.not_managed             # 403 — standalone server refuses POST /v1/shutdown; use `any stop` or a signal

pair.disabled                    # 409 — pairing is disabled (see 30-global-p2p.md § Relay-only device pairing)
pair.busy                        # 409 (HTTP or snapshot) — another pairing session is active in this role, or peer session already claimed
pair.not_found                   # 404 — unknown pairing session id
pair.bad_payload                 # 400 — invalid ANYPAIR1 pairing token or relay URL not in configured p2p.global.relayUrls
pair.wrong_role                  # 400 — scanned token carries the same role as this device
pair.bad_code                    # 400 — verification code is not 6 ASCII digits
pair.invalid_state               # 409 — pairing action is not valid in the session's current state
pair.already_claimed             # 409 — POST /v1/auth/pair/:id/claim was already called for this session
pair.cooldown                    # 429 — holder hit wrong-code cooldown on POST /v1/devices/pair (Retry-After header and details.retryAfterSeconds)
pair.relay_unreachable           # 503 (HTTP or snapshot) — no pairing relay could be reached
pair.peer_disconnected           # 503 (HTTP or snapshot) — peer disconnected before pairing finished
pair.expired                     # 409 (HTTP or snapshot) — pairing session deadline elapsed
pair.rejected                    # 409 (HTTP or snapshot) — pairing cancelled locally or rejected by peer
pair.wrong_code                  # 400 (HTTP or snapshot) — 6-digit PAKE verification failed
pair.network_mismatch            # snapshot — offered account belongs to another network than this server's nodeconf or network pin
pair.bad_offer                   # snapshot — invalid or tampered signed account offer
pair.grant_unconfirmed           # snapshot — account seed was already sent (keySent: true), but joiner did not confirm boot
pair.protocol_error              # 400 (HTTP or snapshot) — pairing wire protocol violation
pair.boot_failed                 # snapshot — standalone joiner failed to boot after receiving the seed (a terminal snapshot may also surface boot codes such as storage.no_space, auth.already_authorized, auth.account_in_use, auth.account_key_mismatch, auth.network_mismatch, auth.network_pin_corrupt, auth.passkey_required, sdk.crdt_version_newer, sdk.store_corrupt)

space.not_found                  # 404 — the account has no such space; on GET …/children and the /v1/children/:childId routes, which ask the network: the coordinator does not know the space. GET …/children answers space.not_pushed instead for a space the account holds as active; the /v1/children/:childId routes answer space.not_found for the account's own child that has not reached the network yet too
space.not_accepted               # 409 — join pending approval; space not materialized yet
space.not_available              # 409 — the space is known but does not open on this device: its local storage fails to open, or its pull from the nodes fails (details.spaceId). Not permanent: retry on a user action or a space-list update, not in a loop
space.deleted                    # 409 — space is deleted (row is a tombstone); 1-1s re-creatable via one-to-one start; a space of another account joinable again via POST /v1/spaces/join; on GET …/children and on the members and acl routes under /v1/children/:childId: the coordinator holds the space as deleted or in deletion
space.already_member             # 409 — POST /v1/spaces/join by an active member, or with a guest token for a space tracked outside guest mode
space.not_invite_pending         # 409 — invite accept/decline on a space not awaiting direct-add approval
space.not_a_member               # 409 — invite accept by an account the space's ACL has removed since the add; the row turns deleted
space.join_not_pending           # 409 — POST …/acl/cancel-join with nothing to withdraw: the row is not joining, or the owner accepted first (the row settles to active on its own); a request gone with no membership behind it is settled by the call itself (204, row deleted)
space.read_only                  # 403 — synced write into a space this account cannot write (guest access, reader role, or removed from the space)
space.derived_exists             # 409 — POST /v1/spaces with an anySpaceType the account's derived space serves, on a device that holds that space; details.spaceId names it
space.derived_undeletable        # 409 — DELETE on a derived space; derived spaces are permanent
space.derived_unshareable        # 409 — invite create, guest key or direct add on a derived space; a derived space belongs to its account alone
space.unsupported                # 405 — the route is not available on the tech space (allowed there: bundles, type reads and dataset declarations on bundle roots, records on bundle roots, GET space, sync-status, debug)
space.has_children               # 409 — DELETE /v1/spaces/:spaceId on an organization this account owns, or whose owner this device does not know, that still has child spaces, the ones the account is no member of and the ones still in deletion included; nothing is changed — delete the children (DELETE /v1/children/:childId each one GET …/children lists), then the organization once that list is empty. details.childSpaceId names a child that is in the account's own space list, and is absent when the list holds none: a child the coordinator's list does not show, refused or not pushed yet, is removed with DELETE /v1/spaces/:spaceId, and the delete is made again. Also POST /v1/account/deletion while a space the account owns holds a child space of another account, with no details; nothing is changed — delete those children (DELETE /v1/children/:childId), or hand their organizations to another owner (POST …/acl/ownership), then ask again
space.parent_not_available       # 409 — the parent of a child is not on the network yet: the coordinator does not know it, or cannot read its ACL; a later request can succeed. POST …/retry-push: refused for it (recorded as the row's refusal); also the account's own parent, or one this device does not store, when the nodes answer that they do not hold it yet (nothing recorded; a node out of reach or one that gives no answer is 503 network.unreachable). The same code, at once, from POST …/invites, …/acl/add and GET …/children on a child refused for it. GET …/children: the coordinator knows the parent and its ACL has not reached the network yet, which passes by itself. POST /v1/children/:childId/acl/remove, …/acl/ownership and DELETE /v1/children/:childId: the coordinator cannot read the ACL of the child's parent. POST /v1/spaces/:spaceId/acl/add, /acl/accept and /acl/ownership of a child and POST /v1/spaces/join of one: the same, a state that passes by itself. Wait, or ask at once with retry-push
space.parent_deleted             # 409 — the parent of a child is deleted, or its deletion is under way. POST …/retry-push: refused for it (recorded as the row's refusal); the server does not ask again by itself, only retry-push does. The same code, at once, from POST …/invites, …/acl/add and GET …/children on a child refused for it. POST /v1/children/:childId/acl/remove, …/acl/ownership and DELETE /v1/children/:childId, POST /v1/spaces/:spaceId/acl/add, /acl/accept and /acl/ownership of a child and POST /v1/spaces/join of one: the parent of that child is deleted or in deletion. Does not pass by itself: remove the child (DELETE /v1/spaces/:spaceId), keep it as a local space, or POST …/retry-push once the owner of the parent has taken the deletion back (a pending deletion of that owner's account, reverted with DELETE /v1/account/deletion); a child refused meanwhile stays refused after the revert until that retry
space.parent_invalid             # 409 — POST /v1/spaces with a parentSpaceId the account's list shows is not an organization: a space of type any.space or of any other type, a child, a derived, a one-to-one or the tech space (a parent whose row has no type yet is not judged: the child is created, and its row reads refusal parent_invalid once the coordinator refuses it); POST …/retry-push when the coordinator says the same (final), and POST …/invites, …/acl/add and GET …/children on a child refused for it
space.parent_permission_denied   # 403 — this account's role in the parent space does not allow the operation: POST /v1/spaces with a parentSpaceId whose live ACL (when loaded) or row shows the account's role below writer (nothing is created; an unloaded parent whose row has no role yet is not judged), POST …/retry-push below writer, GET …/children and POST /v1/children/:childId/acl/remove below admin, a removal by an admin of an account that is an admin or the owner of the parent, POST /v1/children/:childId/acl/ownership and DELETE /v1/children/:childId from an account that is neither the owner of the parent nor the child's own owner; POST …/invites, …/acl/add and GET …/children on a child refused for the role
space.child_limit_reached        # 409 — POST …/retry-push: the owner of the parent space is at its child-spaces limit (childSpaces on GET /v1/account/limits of that account), whoever created the child; the same code from POST …/invites, …/acl/add and GET …/children on a child refused for it
space.not_child                  # 409 — POST …/retry-push or a /v1/children/:childId route on a space the account's list shows has no parent; DELETE /v1/children/:childId also on an active top-level space of another account, an organization included, which the coordinator shows. On such a space POST /v1/children/:childId/acl/remove and …/acl/ownership answer acl.forbidden, or members.not_found for an identity that is no account of it
space.not_stored                 # 409 — POST …/retry-push on a device that holds no copy of the space; a device that holds it retries the push
space.not_pushed                 # 409 — POST …/invites, …/guest-key or …/acl/add by the owner of a space the coordinator does not know yet: the first push of the account's own space has not landed within the call's wait of 20 seconds. The reply carries Retry-After: 30, the seconds between two tries of the push: the space is in the account's list and reaches the network by itself, so repeat the call after that time. Also GET …/children, at once and with no Retry-After, for a space the account holds as active and the coordinator does not know yet: a parent created a moment ago. Only a row with no refusal answers it: a refused child answers the code of its refusal

members.not_found                # 404 — the member a members / ACL operation names is unknown: GET …/members/:identity, or an identity the space's ACL holds no account of on POST …/acl/remove, …/acl/permissions and …/acl/ownership, under /v1/spaces/:spaceId and /v1/children/:childId alike; on remove also one removed already, so a repeated remove reads as done, or a pending joiner, whose request is declined instead
acl.forbidden                    # 403 — the ACL refuses the operation for this account's permissions (invite create and direct add take an admin or the owner; giving the admin role on an accept, a direct add or a permission change, and changing or removing an admin, take the owner), or the coordinator refuses the owner's make-shareable for an account it does not hold as the owner
acl.limit_reached                # 409 — the coordinator refuses an ACL operation for the space owner's plan, whoever calls: the owner's shared spaces on the first share of a space (invite create, guest key, direct add), or the space's readers or writers (accept, change permissions, direct add, guest key). A plan that allows at most one reader and one writer refuses every record that lets an account in, whatever role it leaves the account with (accept, direct add, guest key, invite create, and a new request of the joiner's POST /v1/spaces/join, which writes no row; a join whose request stands on the ACL already posts nothing and answers 202), and takes removals, read-key changes, ownership changes and cancel-join. One code for both limits; GET /v1/account/limits reads the shared-spaces limit. Also the limit of spaces for one account, at the push of a child space: POST …/retry-push when the coordinator refuses the child again because the account that created it is at that limit (refusal space_limit_reached on the row), and POST …/invites, …/acl/add and GET …/children on that child. The message names the limit; no route reads its number
acl.record_not_found             # 404 — the ACL record the operation names does not exist
acl.already_member               # 409 — POST …/acl/add names an account that holds a role in the space in this device's copy of the ACL: the caller, a member, an account whose direct-add invite is pending or declined. The whole batch is refused: nobody of it is added, no ACL record is sent, the space is not made shareable by the call and no member is notified again. Answered before any network request: with no network, for a space not pushed yet and on a refused child. An account another device added, whose record has not reached this device, is refused by the network as a record built on a stale head, not with this code
acl.not_parent_member            # 409 — only a member of the parent space becomes a member of a child space: POST …/acl/add when an added account is not one (nobody of the batch is added), POST …/acl/accept when the joiner left the parent after asking, POST /v1/spaces/join when this account is not one (no row is written), an ownership change (POST …/acl/ownership on the child, or under /v1/children/:childId) whose new owner is not one
acl.no_guest_role                # 409 — an organization (type any.organization) and its child spaces (any.organization.space) have no guest role: POST and DELETE …/guest-key always, and POST …/acl/add, …/acl/permissions and …/acl/accept when they name the guest role (nobody of the batch is added, no change of it is made). For any caller, before its role is checked and with nothing sent; a read-only member is a reader. A refused child answers it on a device that stores the child: on any other device the guest key routes and a direct add at guest answer the code of its refusal
acl.space_deleted                # 409 — the network refuses an ACL change for a space it holds as deleted or in pending deletion: the space's owner requested the deletion of their account (POST /v1/account/deletion), or the space is deleted on the network
invite.invalid                   # 400 — invite token malformed or not decodable as an invite
invite.duplicate                 # 409 — POST …/invites while this device's copy of the ACL holds the space's invite, whoever minted it: a space holds one, and a mint replaces nothing — revoke it to mint another. A mint fails when another invite reaches the ACL while it runs, or has not reached this device yet, and is safe to repeat: repeated once the device has that invite, it answers this code
invite.not_found                 # 404 — GET or DELETE …/invites/:recordId for an unknown or revoked record
invite.revoked                   # 410 — POST /v1/spaces/join by a non-member with an invite the space's ACL no longer holds: revoked, replaced or never minted
guest_key.not_found              # 404 — revoke with no active guest key
identity.not_found               # 404 — GET /v1/identities/:identity for an identity not in the directory
identity.icon_not_found          # 404 — GET /v1/identities/:identity/icon: identity unknown, its resolved profile names no usable avatar, or the avatar is over the size cap and refused unread
account.icon_not_found           # 404 — GET /v1/account/icon with no avatar set
account.icon_too_large           # 413 — PUT /v1/account/icon body over the 1 MiB avatar cap
account.icon_not_image           # 415 — PUT /v1/account/icon whose bytes are not a PNG, JPEG, GIF, WebP, AVIF, HEIC, HEIF, BMP, ICO, TIFF or JXL image (by signature; SVG refused)
account.plan_required            # 409 — a sync plan is required to write to the network: POST …/retry-push (the refusal on the child's row is unchanged), and every ACL, invite and guest-key write (under /v1/spaces/:spaceId and /v1/children/:childId alike, POST /v1/spaces/join with a member invite and DELETE /v1/spaces/:spaceId on a joining row included)
account.deletion_pending         # 409 — POST /v1/account/deletion while a deletion is already pending; POST …/retry-push of a child space while the deletion state this device keeps reads pending: the coordinator accepts no space of the account, and the refusal on the child's row is unchanged
account.deletion_not_pending     # 409 — DELETE /v1/account/deletion with no deletion pending
account.deleted                  # 409 — POST or DELETE /v1/account/deletion once the network has deleted the account's data; POST …/retry-push of a child space when the coordinator accepts no space of the account and the deletion state this device keeps does not read pending: the account is deleted, or the device has not read a pending deletion yet. The refusal on the child's row is unchanged
account.not_on_network           # 409 — POST or DELETE /v1/account/deletion for an account the network has never registered
account.network_unavailable      # 503 — POST or DELETE /v1/account/deletion: the network did not complete the call

bundle.not_found                 # 404 — no live install for the bundle id in this space (on DELETE …/bundles/:bundleId: no row for the id; a dead winner's row still gets its losers swept, 204)
bundle.not_ready                 # 409 — the winner's tree (or the registry) has not reached this device yet, incl. a tree the SDK does not hold at all right after a join; retry
bundle.not_loser                 # 409 — resolve target is the current winner or was never claimed
bundle.loser_not_ready           # 409 — resolve: the losing root is still syncing / inside the grace window, the server keeps retrying; DELETE …/bundles/:bundleId: a loser's tree has not reached this device, nothing deleted, retry
bundle.reserved                  # 409 — a client ensure with an id under the server's `system:` prefix (the embedded catalog's ids)
catalog.not_found                # 404 — GET /v1/catalog/:usecaseId or POST …/setup naming no usecase of the embedded catalog (details.usecaseId)

object.not_found                 # 404 — objectId unknown or deleted in this space (per-object query, editor, markdown, history …)
object.no_read_key               # 409 — the object holds a change encrypted with a read key this device does not have (read, write, history); not permanent: the object opens once the key syncs
object.deleted                   # 410 — an id naming a deleted object, type or collection (distinct from never-existed): GET or DELETE …/objects/:objectId, the …/types/:typeId and …/collections/:collectionId routes, a type or collection id on the membership POSTs, `from` / `type` / `collections` on POST …/objects, a bundle's root or child type and collections, a file attach (POST …/objects/:objectId/files)
record.deleted                   # 410 — a write addressed a tombstoned record (a block, a message, a runtime record): the id is burned for good, never reused
record.wrong_object              # 400 — a write to a shared dataset (modify, delete-records) names a record of another object: a record id is the plain id or `<objectId>/<recordId>` of the request's own objectId, and a plain id never holds `/` (details.objectId, details.dataset)
object.derived_undeletable       # 409 — DELETE on a derived object (a bundle root installed with derived:true, e.g. the general chat), or DELETE …/bundles/:bundleId on a derived install; derived objects are permanent
object.id_required               # 400 — the object id in the path, body or query string is a serialized nil ("None", "null", "undefined", …): the caller's id variable was unset; never a store lookup failure
object.ambiguous_id              # 409 — a short object id matches several objects in the space (details.shortId, details.candidates: at most 10 `{id, name}`); nothing is executed, retry with a longer id (03-api.md § Object ids)

dataset.unknown                  # 400 — a record write (modify / delete-records / upsert) names a storage collection the space does not serve as a records dataset (details.dataset): no part declares it, or it is a module's storage collection (chat_messages, editor_blocks — written through the module's routes, never upsertable). Also a per-object read (POST …/query[/subscribe], …/aggregate), on an object the space has, of a storage collection the space does not have (details.dataset, details.objectId): 03-api.md § Data plane
dataset.not_declared             # 400 — a write into a storage collection the object's type does not declare (details.dataset, details.objectId): the space serves it, but no part of the object's type owns it — set that type first (a definition object owns its own datasets); no write sets one; also a property value written under an owner the object does not have — neither its type nor a collection it is filed under (the message names the owner and the object's current type and collections)
dataset.not_shared               # 400 — a read across objects (POST …/datasets/query[/subscribe], …/datasets/aggregate) names a dataset that is not declared `shared`, or one the space does not hold (details.dataset); read it per object through POST …/query
dataset.undeletable              # 409 — a record delete (POST …/delete-records, or a delete op in POST …/modify) on a dataset declared `deleteBy: none` (details.dataset, details.objectId): the dataset refuses record deletes; nothing was written and every record stays live. A module dataset (editor, chat) cannot declare the policy: `409 dataset.module_owned`
dataset.not_found                # 404 — the :collection segment of an editor route names no editor dataset in this space (details.collection): neither editor_blocks nor a namespaced <typeId>_<key> instance a part declares with module "editor"
dataset.validation               # 400 — schema or handler rejected ops
dataset.key_conflict             # 409 — a part or dataset with this key already exists on the type (details.key when the draft names one); a module's canonical dataset declared a second time collides on its key
dataset.module_unknown           # 400 — the dataset names a module this server does not compile in (records, editor, chat)
dataset.module_owned             # 409 — a field or index declaration on a module-served dataset (editor, chat): the module owns the schema, the dataset declares no fields and no indexes
dataset.module_reserved          # 400 — a part or dataset draft (on a type, or in a bundle body) names a module reserved to the server's own installs (no shipped module is)
dataset.decl_invalid             # 400 — malformed part or dataset declaration (non-slug key, a records dataset without a key in a part draft, a non-dynamic records dataset with no fields, author mutability without a creator stamp, duplicate stamp kind, required additive field, `shared` on a module dataset, …); an index draft the dataset cannot build (a path that is not a declared string, number, boolean or datetime field, a taken key, more than four fields, a ninth index); removing a field that a declared index names or that leaves a non-dynamic dataset with no fields (or without a required creator stamp)
dataset.immutable                # 400 — PATCH a pinned part or dataset-def path (part: name, icon, pos, hidden, ui, uses are mutable; head: description, displayName, search.title/text/scope; field: name, description, xFormat.*); details.path

upsert.requires_user_ids         # 400 — upsert on a dataset not declared idRule "user"
# per-record rejection codes inside the 200 body's rejections[] (never HTTP errors):
#   upsert.immutable_field / upsert.not_author / upsert.record_deleted / upsert.rejected

filter.unknown_operator          # 400 — filter names an operator outside the grammar (details.operator, details.path); message lists the supported set
filter.invalid                   # 400 — any other filter-grammar violation (wrong operand type, malformed $and/$or array, bad $regex, …); message carries the parser's path + reason (details.path, details.operator). Filters parse at the request boundary, so these never surface mid-subscribe. Both codes also answer a bad `filter` on POST /v1/spaces/:id/search

type.not_found                   # 404 — unknown typeId on GET/DELETE …/types/:typeId, GET …/types/:typeId/properties (existence-checked: a real type with no properties answers 200 [], an unknown id never does) POST …/properties/:objectId/type/:typeId, POST …/objects and POST …/bundles/:bundleId/children (`type` names a type the space does not have); 400 when a bundle ensure's rootType does — an unknown rootProperties owner is collection.not_found
membership.wrong_slot            # 400 — a write put a known collection id in any.type or a known type id in any.directCollections through a raw route (POST …/modify on the objects row, a bundle child); the membership routes and POST …/objects answer type.not_a_type / collection.not_a_collection instead
membership.type_required         # 400 — a raw write cleared any.type; every object has exactly one type (POST …/objects without `type` and a bare bundle body without `rootType` answer request.missing_field)
membership.meta_type             # 400 — a write set a meta id (`any`, `type`, `collection`, `spaceIndex`) as any.type: on create, retype, a raw write, a bundle root or a bundle child; also `collection.parentId` (on collection create, PATCH, properties set, or modify), or POST …/objects whose `from` names a definition's own row (a type's or a collection's, the general chat root included)
type.not_a_type                  # 400 — a …/types route, or POST …/properties/:objectId/type/:typeId, names a user COLLECTION (details.collectionId): use the …/collections routes, or file the object with POST …/properties/:objectId/collections/:collectionId. A registered collection's id (miniapp, bin, template) has no type row at all and answers type.not_found
type.xkey_required               # 400 — a type or a collection created without an xKey (both need a stable handle)
type.reserved_carrier            # 400 — object create `type`, POST …/properties/:objectId/type/:typeId, a bundle's rootType or a bundle child's type, or an `any.type` op through …/modify names a type whose part declares a reserved module: that type is carried only by its own root (details.typeId)
type.xkey_conflict               # 409 — the xKey is already a handle in this space, on EITHER surface: a type's xKey or id (details.xKey, details.existingTypeId), or a collection's (details.xKey, details.existingCollectionId) — a collection never takes a type's handle and vice versa; on POST …/types, POST …/collections, a POST …/bundles install or adopt and an xkey change through POST …/properties/:id/set/type|collection also a handle the usecase catalog declares that the writer is not a catalog bundle declaring (not in the tech space) (details.xKey, details.catalogBundleId, details.usecase, details.spaceId); also raised by POST …/bundles and POST /v1/catalog/:usecaseId/setup when an install's xKey is already held — install path only, never on adopt (details.existingTypeId or details.existingCollectionId by the holder's surface; details.bundleId; a setup adds details.usecase, details.usecaseId)
type.registered                  # 400 — add/patch/remove a property, part or dataset, or PATCH or DELETE the type itself, on a built-in or registered type; also a column write on a registered built-in collection (declarations are static)
collection.not_found             # 404 — unknown collectionId on GET/PATCH/DELETE …/collections/:collectionId, GET …/collections/:collectionId/properties, `collection.parentId` (on collection create, PATCH, properties set, or modify), and POST …/properties/:objectId/collections/:collectionId; 400 when a bundle ensure's rootCollections names a collection the space does not have
collection.not_a_collection      # 400 — a …/collections route (including `collection.parentId` on create, PATCH, properties set, or modify), or POST …/properties/:objectId/collections/:collectionId, names a user TYPE: use the …/types routes, or set it with POST …/properties/:objectId/type/:typeId. A registered type's id (page, dataview) answers collection.not_found
collection.registered            # 400 — PATCH the metadata of a registered built-in collection (miniapp, bin, template), DELETE it or the meta row `collection`, or set one as `parentId` on a collection: it is statically declared (a column write on one is type.registered)
collection.cycle                 # 409 — `collection.parentId` (on collection create, PATCH, properties set, or modify) introduces a cycle in the collection hierarchy
collection.depth_exceeded        # 400 — `collection.parentId` (on collection create, PATCH, properties set, or modify) exceeds the 16-ancestor depth cap
collection.limit_exceeded        # 400 — an object membership write (object create, attach collection, bundle rootCollections, or modify on `any.directCollections`) exceeds the 64-direct-collection cap
template.type_mismatch           # 400 — POST …/objects with `from` and a `type` that is not the source's type (details.from, details.type): a copy keeps the source's type; omit `type`
template.record_refused          # 409 — POST …/objects with `from`: a record of the source no longer passes its dataset's create rules (a required field unset since), or a handler rejects it at apply (details.from); the half copy is deleted — repair the source
property.not_found               # 400 — a value write names a property the owner — the object's type or one of its collections — does not declare
property.kind_mismatch           # 400 — a value write violates the property's pinned kind
property.xkey_conflict           # 409 — add/rename a property to an xKey another property of the same type or collection holds (details.xKey, details.existingPropId); a preflight, not a guarantee
property.immutable               # 400 — PATCH a pinned path (kind/scope/items/properties); details.path
property.format_invalid          # 400 — descriptor vocabulary problem on create/PATCH, property or dataset field: slug does not fit the pinned kind, reserved slug/key (tags, validate, compute), unparseable relation.filter, empty slug
property.format_violation        # 400 — a property VALUE write does not fit its descriptor's current slug (details.propId, format = the slug, reason)

device.not_found                 # 404 — peer id not in this device's registry: pruned (tombstones are sticky), unknown, or not synced here yet
device.app_not_installed         # 409 — activate with a peerId whose row doesn't carry the app in this device's registry (may pass after sync)
device.self_delete               # 400 — DELETE of this server's own row refused (the sticky tombstone would lock the installation out; prune from another device)
device.pruned                    # 409 — this device was pruned: PUT /me is absorbed by the row's tombstone, activate is refused (without writing when the prune is already known); the peer id can never re-register (fresh `any init` to re-derive keys)

file.not_found                   # 404 — unknown fileId / objectId, or files query before the first attach
file.not_durable                 # 409 — offload refused: local bytes are the only copy (not backed up yet)
file.not_available               # 409 — the first byte asked for is not local and not fetchable yet (no reachable peer holds it, and it is not durable yet, there is no public read base, or the public read cannot reach its host or gets a 429 or 5xx); retry after the row gains networkSign, or once the network is back. Also an avatar download whose bytes the network cannot serve yet
file.variant_invalid             # 400 — variant/variantOf pairing broken, or original on a different object

history.version_not_found        # 404 — unknown version (ChangeId), or not in this object's DAG
history.view_too_large           # 413 — materializing that version blew the SDK's view bound; narrow with dataset/recordId
history.truncated                # 404 — the causal past needed is not on this device (reserved; the SDK keeps full history)

chat.text_required               # 400 — send with no text, attachments or control; edit without `text`, or leaving neither text nor attachments
chat.text_too_long               # 400 — text over the byte cap (details.max_bytes, details.got_bytes)
chat.reply_id_invalid            # 400 — replyToMessageId too long
chat.agent_invalid               # 400 — malformed agent group
chat.attachments_invalid         # 400 — malformed attachments
chat.context_invalid             # 400 — malformed context
chat.control_invalid             # 400 — malformed control
chat.emoji_invalid               # 400 — reaction emoji empty or over 64 bytes
chat.not_found                   # 404 — unknown message id
chat.not_author                  # 403 — edit / delete of another member's message

blocks.type_required             # 400 — block create without a type
blocks.not_found                 # 404 — unknown block id

markdown.no_match                # 400 — an edits[i].oldText not found in the current rendering (details.editIndex); GET .../editor/:collection/markdown and quote exactly
markdown.ambiguous_match         # 400 — oldText occurs >1 times without replaceAll (details.editIndex, details.occurrences); add context or set replaceAll
markdown.overlapping_edits       # 400 — two edits matched intersecting text (details.editIndices); merge them into one edit
markdown.block_too_large         # 400 — a block's text is over the per-block cap on PUT, PATCH or append; nothing written (details.blockIndex, details.gotBytes, details.maxBytes); split the block
markdown.conflict                # 409 — a markdown PUT whose ifVersion the document moved past; nothing written (details.content, details.version); merge and retry with details.version

aggregate.bad_pipeline           # 400 — unparseable pipeline, unknown stage, or $text/vector outside the pushdown prefix
aggregate.limit_exceeded         # 400 — a blocking-stage bound blew (details.limit: group | accumArray | memory)

local.disabled                   # 409 — local store disabled (local.enabled: false); existing collections untouched on disk
local.collection_not_found       # 404 — collection not ensured yet (PUT /v1/local/collections), or already dropped
local.bad_index                  # 400 — an index in ensure/indexes was rejected (same name, different definition; invalid name); ensure leaves no collection behind
local.bad_name                   # 400 — scope / spaceId / name failed validation (name: ^[a-z0-9][a-z0-9_-]{0,63}$)
local.bad_sink_target            # 400 — a pipeline $out / $merge into / $lookup from names a collection outside the local store
local.doc_not_found              # 404 — get / update (without upsert) of an unknown id
local.duplicate_id               # 409 — insert of an id that already exists
local.unique_violation           # 409 — a unique index rejected the write
local.too_many_docs              # 400 — insert/upsert over 1000 docs in one request (details.max / got)
local.bad_filter                 # 400 — filter failed to parse (filter.* codes cover the boundary check; this is the store-side fallback)
local.bad_sort                   # 400 — a sort that is not an array of strings, or an unparseable sort key
local.bad_modifier               # 400 — unparseable or unknown-operator modifier
local.bad_pipeline               # 400 — unparseable pipeline, sink into the aggregated collection, sink result without id, $lookup from another collection
local.limit_exceeded             # 400 — a blocking-stage bound blew (details.limit: group | accumArray | memory)
local.bad_export                 # 400 — import of a file that is not an export this server reads: not gzip, foreign format/version, a section shorter than its count, a non-object or id-less document, bytes past the last section, an untagged collection name (details.imported = collections completed before it)

access.disabled                  # 409 — no access.redeemUrl configured (a named nodeconf gets no default)
access.request_rejected          # 400 — the invite service refused the request (details.code)
access.signature_rejected        # 401 — the invite service could not verify this account's signature
access.code_not_found            # 404 — unknown invite code
access.code_unusable             # 409 — disabled, expired or exhausted code (details.code)
access.rate_limited              # 429 — the invite service is throttling this client
access.unavailable               # 502 — the invite service is unreachable or answered unexpectedly

push.disabled                    # 409 — push notifications not configured (push.enabled / push.peerId), or the SDK has no push node

events.payload_too_large         # 400 — event data exceeds the 64 KiB per-message cap
events.no_read_key               # 409 — network-scope event in a space this identity has no read key for (keyless/guest access)
events.too_many_patterns         # 409 — the space's pub/sub subscription pattern budget (100) is exhausted; narrow or share filters
events.topic_not_owned           # 403 — the type maps into another account's self-owned topic namespace (defensive; server mapping never produces it)

process.not_found                # 404 — progress/finish on a process not live under this account, or cancel with no live match; re-register after restart/expiry
process.ambiguous                # 409 — cancel matched several publishers running the same id; details.identities lists them, pass identity to pick one

index.disabled                   # 409 — search index turned off (index.enabled: false)
index.no_embedder                # 400 — mode=vector without an embedder configured
index.embedder_unavailable       # 503 — mode=vector while the embedder is unreachable (retryable), or answers at another dimension than the index (until it is rebuilt)
index.not_ready                  # 503 — the space's full-text index is being rewritten in place or not created yet (retryable; details.spaceId; index.fts_upgrade.<spaceId> on the process view)
search.bad_mode                  # 400 — mode not hybrid | fts | vector | title
search.bad_scope                 # 400 — scope not a valid slug ([a-z0-9_-], max 64; scopes are an open set)

sdk.not_implemented              # 501 — GET …/sync-status/peers
sdk.not_found                    # 404 — the SDK reports no such target (object, type, property, part or dataset definition)
sdk.crdt_version_newer           # 409 — data was written by a newer release: either the account's tech space carries details.stored > details.supported (POST /v1/auth refuses to boot; a running server turns read-only account-wide, GET /v1/health.crdtVersion), or one space carries newer-version changes (details.scope == "space", details.spaceId; SpaceInfo.upgradeRequired == true, only that space refuses synced writes until upgraded)
sdk.store_corrupt                # 500 — the account's SDK store (sdk.db) has a broken header or a page that fails its checksum while opening (in the quick check on a dirty open or a later read): POST /v1/auth refuses to boot it; never repaired in place — remove sdk.db and the files named after it from the account's sdk dir and boot again: the SDK replays the synced trees into a fresh one; what lived only in sdk.db is lost: the local store, local-scope values and the files bookkeeping (durable files download again, files not yet durable are gone)

storage.no_space                 # 507 — the device has no disk space left: POST /v1/auth could not create the account dir, write the device key or open a store; free space and retry

network.unreachable              # 503 — a call that needs an answer from the any-sync network reached no coordinator or node: POST …/retry-push, GET …/children and the /v1/children/:childId routes; nothing was changed, retry when the network is back. On retry-push also a node that was reached and gave no answer about the child's own parent in its time; a call whose own request ended first is 503 server.unavailable. Also DELETE /v1/spaces/:spaceId on an organization this account owns, or whose owner this device does not know, when the coordinator gave no answer that settles the delete (not reached, none within five seconds, or a failure): nothing is written on this device, and the deletion can be pending on the network when the coordinator took it and its answer was lost. Repeat the call: 204 says the delete is done, by this call or the one before, and another 503 that the coordinator still gave no answer. Also the ACL routes, invite and guest-key writes, join, cancel join and DELETE of a joining space when the coordinator or the space's nodes could not be reached or did not complete the call. An ACL write cut mid-way may have landed: read the state before retrying it; a join and a cancel join are safe to retry
server.unavailable               # 503 — request cancelled / engine tearing down; POST …/invites, …/guest-key or …/acl/add, past the wait for the space's first push, when a request that publishes the record is not answered within 30 seconds or the call does not end within its one minute (the record may stand). A logout or a shutdown does not cancel such a call, and its reply can be lost
server.shutting_down             # 503 — server is shutting down (`POST /v1/auth`, `POST /v1/auth/pair`, `POST /v1/devices/pair`)
server.internal                  # 500 — the embedded usecase catalog failed to compile (catalog routes, and every write the catalog handles gate: type and collection create, a bundle install, an xkey rename)
internal                         # 500 — catch-all
```

Rule: **never leak SDK internal types or file paths in `message` or
`details`.** The code says enough; `details` carries only the
caller-provided identifiers it asked about.

## Panic handler

Echo's recover middleware converts panics to `500 internal` with a
generic message. Stack traces go to the server log, not the response
body.

## Exit codes (CLI)

- `0` — success
- `1` — user error (bad args, 4xx from server)
- `2` — server error (5xx, or a download, export or stream cut mid-transfer)
- `3` — transport error (can't reach server)
