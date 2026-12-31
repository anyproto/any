# HTTP API

## Table of Contents

- [Conventions](#conventions)
  - [Write responses](#write-responses)
  - [Object ids](#object-ids)
- [Endpoint catalog](#endpoint-catalog)
  - [Meta](#meta)
  - [Auth](#auth)
  - [Account](#account)
  - [Spaces](#spaces)
    - [Child spaces](#child-spaces)
    - [Query / subscribe the space list](#query--subscribe-the-space-list)
    - [Dataset schema discovery](#dataset-schema-discovery)
    - [Update space metadata](#update-space-metadata)
    - [Per-space settings (account-private)](#per-space-settings-account-private)
    - [Force a head-sync round (sync now)](#force-a-head-sync-round-sync-now)
  - [Bundles](#bundles)
  - [Catalog](#catalog)
  - [Objects](#objects)
    - [Blocks](#blocks)
      - [Read blocks](#read-blocks)
      - [Create](#create)
      - [Patch](#patch)
      - [Delete](#delete)
      - [Subscribe](#subscribe)
    - [Create an object](#create-an-object)
    - [The wiki tree](#the-wiki-tree)
    - [Moves (drag-and-drop)](#moves-drag-and-drop)
    - [Object deletion](#object-deletion)
    - [Links and backlinks](#links-and-backlinks)
  - [Data plane](#data-plane)
    - [Snapshot request body (shared by both `…/query` and `…/query/subscribe`)](#snapshot-request-body-shared-by-both-query-and-querysubscribe)
    - [Modify records](#modify-records)
    - [Aggregate](#aggregate)
    - [Subscribe (Server-Sent Events)](#subscribe-server-sent-events)
  - [Version history](#version-history)
    - [List changes](#list-changes)
    - [View at a version](#view-at-a-version)
    - [One record at a version](#one-record-at-a-version)
    - [Diff](#diff)
  - [Types](#types)
    - [Parts and modules](#parts-and-modules)
    - [Runtime dataset schemas](#runtime-dataset-schemas)
    - [Shared datasets](#shared-datasets)
    - [Declared indexes](#declared-indexes)
    - [Upsert records](#upsert-records)
    - [Built-in `dataview` type](#built-in-dataview-type)
    - [Built-in hidden type: `page`](#built-in-hidden-type-page)
  - [Collections](#collections)
    - [Built-in collections: `miniapp`, `bin`, `template`](#built-in-collections-miniapp-bin-template)
  - [Properties (values on objects)](#properties-values-on-objects)
  - [Chat (the `chat` module)](#chat-the-chat-module)
    - [Message wire shape (read path)](#message-wire-shape-read-path)
    - [Send](#send)
    - [Read](#read)
    - [Edit / delete (own only)](#edit--delete-own-only)
    - [React (toggle)](#react-toggle)
  - [Read state](#read-state)
  - [Files (files v2)](#files-files-v2)
    - [Upload (attach)](#upload-attach)
    - [Download (content)](#download-content)
    - [Payload-row query / subscribe](#payload-row-query--subscribe)
    - [File cache (account-wide)](#file-cache-account-wide)
  - [Members](#members)
  - [Invites](#invites)
  - [ACL operations](#acl-operations)
    - [Permission / status strings](#permission--status-strings)
  - [Sync status](#sync-status)
  - [Devices](#devices)
  - [Events](#events)
  - [Processes](#processes)
  - [Local store](#local-store)
  - [Push notifications](#push-notifications)
  - [Debug (diagnostic)](#debug-diagnostic)
- [Middleware](#middleware)
- [Pagination](#pagination)
- [Idempotency](#idempotency)

## Conventions

- **Framework**: `github.com/labstack/echo` (v4).
- **Base path**: `/v1/`. All endpoints are versioned from day one.
- **Media type**: `application/json; charset=utf-8` for request bodies
  and responses. A `POST`, `PUT`, `PATCH` or `DELETE` body with a missing
  or different `Content-Type` answers `415
  request.unsupported_media_type`; a request without a body needs no
  header. Exceptions: file attach, the avatar upload and the
  local-store import take a raw file as the body, subscribe streams are
  `text/event-stream`, and file content downloads are the raw bytes
  (§ Files).
- **IDs in the path**: `{spaceId}`, `{objectId}`, `{typeId}`, `{propId}`
  are URL-safe strings. Path segments are URL-encoded. An `{objectId}`
  may be a short id (§ Object ids).
- **Success**: `200 OK` for reads, `201 Created` for creates,
  `204 No Content` for side-effect-only endpoints (e.g.
  `PUT /v1/account/metadata`, `PATCH /v1/spaces/:spaceId`,
  `DELETE /v1/spaces/:spaceId/objects/:objectId`).
- **Errors**: see `06-errors.md`. Always JSON, always the same shape.
- **Bodies**: request/response types live in `internal/api/`, shared by
  server and CLI. Most request bodies are a closed field set (the
  OpenAPI spec marks which) — an unknown top-level key answers
  `400 request.unknown_field` naming the accepted fields; an
  unparseable body is `400 request.bad_json`.
- **Dataset reads go through `/query` and `/query/subscribe`.**
  The compiled-in modules (chat, editor) keep bespoke handlers for
  *writes* only — POST/PATCH/DELETE and reactions. Reads always go
  through the per-object query primitive with the matching `dataset`
  value — the storage collection name (`chat_messages`,
  `editor_blocks`, a namespaced `<typeId>_<key>`, …). A shared
  dataset is also read across its objects through
  `…/datasets/query[/subscribe]`. One read path for every dataset,
  one wire shape for every snapshot. The lone exception is
  `GET …/editor/:collection/markdown`, which renders blocks to
  markdown bytes — a transform, not a dataset read.

### Write responses

Every dataset write — `Space.Modify` / `Space.Delete` and the bespoke
chat (send / edit / delete / react) and editor (create / patch /
delete) handlers — returns the same shape, `api.ModifyResult`:

```json
{ "versionId": "<change VersionId>",
  "changeId":  "<changeId>",
  "recordIds": ["<id>"],
  "rejections": [] }
```

- `versionId` is the **change's** VersionId. Clients running the
  subscribe-then-query-then-apply recipe stamp `_ver.<op.path> =
  versionId` on the accepted paths to pre-seed dedup against the
  matching live event, and use it to order their own writes against
  remote ones. (Distinct from `_ver.id`, the per-record creation
  marker — a stable id, not a per-edit version.)
- `changeId` is the change's CID; empty on local-scope writes and when
  no change was written.
- `recordIds` mirrors the input record order. On creates it carries the
  server-derived id (`recordIds[0]`); on edit / delete / react it echoes
  the target id.
- `rejections` is omitted unless a handler dropped an op or record. A
  record refused because it does not exist here (a strict modify of an
  absent id, or an author-gated delete of one) is left out of the
  change, and when no record of the batch remains, no change is written
  (`versionId` and `changeId` are `""`; never stamp `_ver` with an empty
  `versionId`). The bespoke chat/editor handlers answer a rejected op
  with an error response instead, so it never appears there.

Writes never return the record body — read it back through `/query` (or
live via `/query/subscribe`). One write shape across the whole API.

### Object ids

Wherever a request names an object — the `:objectId` path param, the
top-level body `objectId`, `?objectId=` on the file list — the value is
a full id or a short id:

- A full id is 59 characters and is used as is.
- A short id is the head of the id: an optional `bafyrei`, then 5 to 52
  of the characters that follow it (`[a-z2-7]`). A value that starts
  with `bafyrei` is read as carrying the prefix.

Anything else is `400 request.invalid_field`; a serialized nil is
`400 object.id_required`.

A short id is resolved within the space, against the rows of the
`objects` collection:

- One match: the request proceeds with the full id.
- No match: `404 object.not_found`, on every route — also where an
  unknown full id answers 2xx.
- Several: `409 object.ambiguous_id` listing the matches (at most 10),
  and nothing is executed. Retry with a longer id.

```json
{ "error": { "code": "object.ambiguous_id",
    "message": "short id \"ab3xqd\" matches 2 objects in this space; retry with a longer unambiguous id",
    "details": { "shortId": "ab3xqd",
      "candidates": [ { "id": "bafyreiab3xqd…", "name": "Release checklist" },
                      { "id": "bafyreiab3xqd…", "name": "Q3 planning" } ] } } }
```

A short id names whichever object carries it now. A deleted object has
no row, so its own short id answers 404, or runs the request on another
object that shares those characters.

Every other id is a full id: `:typeId`, `:collectionId`, `from`, a chat
message's `context.objectId`, relation values, links and filter
operands. Responses always carry full ids.

## Endpoint catalog

### Meta

| Method | Path               | Purpose                                                        |
|--------|--------------------|----------------------------------------------------------------|
| GET    | `/v1/health`       | server health, version, account id                             |
| POST   | `/v1/shutdown`     | graceful shutdown — managed servers only, control-token gated  |
| POST   | `/v1/tokens`       | create a full-access app token — the server's owner only       |
| GET    | `/v1/keys`         | list the account's keys — the owner only                       |
| POST   | `/v1/keys`         | create a key for an outside tool — the owner only              |
| PUT    | `/v1/keys/:id`     | replace a key's name and access — the owner only               |
| DELETE | `/v1/keys/:id`     | revoke a key — the owner only                                  |
| GET    | `/v1/keys/me`      | what the token of this call opens                              |
| POST   | `/v1/key-requests` | an outside tool asks for a key — needs no token                |
| POST   | `/v1/key-requests/:id/collect` | the tool collects the answer, and its key — needs the request's secret |
| GET    | `/v1/key-requests` | list the requests that wait for an answer — the owner only     |
| PUT    | `/v1/key-requests/:id` | allow or deny a request — the owner only                   |
| GET    | `/v1/openapi.json` | the API's OpenAPI 3.1 spec                                     |

`POST /v1/shutdown` belongs to the server's owner (`02-server.md`
§ Modes): a managed server stops on it with the `X-Any-Control-Token`
header (`403 control.forbidden` without), a standalone server answers
`403 shutdown.not_managed` — it is the user's, stopped with `any stop`
or a signal. Outside the auth guard, so an unauthorized managed server
is still stoppable.

The bodies, replies and errors of `/v1/tokens`, `/v1/keys` and
`/v1/key-requests`: `32-local-auth.md` § App tokens, § Keys and § Asking for a
key.

`/v1/openapi.json` serves the **OpenAPI 3.1** document generated from
the handler annotations and the `internal/api` request structs — the
discovery surface for spec-reading clients. Schema descriptions come from the
struct field comments, so they carry the same guidance the error
messages do. Request schemas whose endpoints enforce the closed body
vocabulary (`request.unknown_field`) are served with
`additionalProperties: false` — the spec is the authoritative list of
which endpoints are strict, declared at discovery time. Not available
in the mobile build (404).

`GET /v1/health` → `{status, version, startedAt, account, login?,
bootstrapping, crdtVersion?, tokensRequired}`. It works on an
unauthorized server too — `account` is then `""`. With tokens required, a
call without a token gets `{status, version, tokensRequired}` only
(`32-local-auth.md`). `login` is present while a login waits for the
account's first sync (§ Auth); `account` stays `""` until it ends.

`networkId` (string, in every full reply): the any-sync network this server
joins — the `networkId` of the nodeconf it resolved at startup, the
same before and after `POST /v1/auth`. The server returns only the id;
clients map well-known ids to names and show any other id shortened.
Well-known ids (Anytype production, Anytype stage) are listed in
`02-server.md` § Health.

`bootstrapping` (bool): `true` while a booted engine's SDK background
boot pass (eager space loading + offline catch-up) is still running;
the server serves throughout, and per-space convergence is
`/sync-status`. `false` when unauthorized and after the pass
completes. See `02-server.md` § Startup / § Health.

`crdtVersion` (`{supported, stored, newer}`, absent when unauthorized):
the account's CRDT data-model version — the one this server's SDK
writes (`supported`), the one recorded on the account's tech space
(`stored`; every release stamps it on first open, and the mark only
ever rises), and `newer`, true when the recorded one is above the
supported one. A newer account refuses to boot (`POST /v1/auth` →
`409 sdk.crdt_version_newer`, `any run` exits with the same reason);
when the raise arrives through sync while the server is running — a
second device upgraded first — the account turns **read-only**: reads
keep serving, every synced write answers `409 sdk.crdt_version_newer`,
and a client shows "upgrade required" off this field. See
`02-server.md` § Health.

### Auth

| Method | Path        | Purpose                                                                 |
|--------|-------------|-------------------------------------------------------------------------|
| GET    | `/v1/auth`  | authorization state, ownership mode + capabilities (`pair` included), local accounts |
| POST   | `/v1/auth`  | create an account, log in with a mnemonic or 32-byte `accountKey` seed, or select a local one, boot SDK; `replace` switches; `409 sdk.crdt_version_newer` for an account a newer release wrote |
| POST   | `/v1/auth/derive` | derive `{accountId, accountKey}` from `{mnemonic, index?}` without touching disk or booting an engine (owner-only, loopback `Host`) |
| DELETE | `/v1/auth`  | tear the account down in place, stay up unauthorized (managed only)     |
| DELETE | `/v1/auth/login` | discard a login that waits for its first sync: end it and remove what it made on this device |
| POST   | `/v1/auth/pair` | start a joiner pairing session (`display` or `scan`) — see `33-pairing.md` |
| GET    | `/v1/auth/pair/:id` | current joiner pairing snapshot (`payload` cleared once terminal) |
| GET    | `/v1/auth/pair/:id/subscribe` | SSE stream of joiner pairing snapshots (`ready`, `snapshot`, `closed`; `payload` omitted) |
| POST   | `/v1/auth/pair/:id/code` | submit the 6-digit verification code (`{code}`) |
| POST   | `/v1/auth/pair/:id/confirm` | accept the verified account offer |
| POST   | `/v1/auth/pair/:id/claim` | managed only: claim `{accountId, accountKey}` once after grant |
| DELETE | `/v1/auth/pair/:id` | cancel an active joiner pairing session (idempotent; no-op once standalone login/completion committed — inspect `GET` or `GET /v1/auth` after 204 when racing completion) |

A server started without a resolvable account (fresh data dir, several
accounts and no selector, or **any managed server** — see `02-server.md`
§ Startup) is **unauthorized**: every `/v1` route except `/v1/health`,
`/v1/shutdown`, `/v1/openapi.json`, `/v1/auth`, `/v1/auth/derive`,
`/v1/auth/pair*`, `/v1/tokens` and
`/v1/local-discovery` returns `401 auth.required`. `POST /v1/auth` boots the account in place; no
restart.

**Creating an account and logging in to one are different paths.**

- **Create** (`{}`): works with no network. The account is open when
  the call returns.
- **Log in** (`mnemonic` or `accountKey`, on a device that holds nothing of
  the account): the account exists elsewhere, so the server keeps it
  closed until its space registry (the tech space) has synced once,
  from a sync node or from another device of the account reached
  directly. Until then `GET /v1/auth` reads `authorized: false` with a
  `login` object, and every guarded route but
  `DELETE /v1/account/deletion` (§ Account → Deletion) and
  `POST /v1/account/access-code` (§ Account → Access codes) answers
  `503 auth.login_pending`. Nothing runs against the unsynced account:
  no device registration, no push subscription, no indexing. The call
  itself returns at once; follow the wait with `GET /v1/auth?wait=<revision>`
  (below). With no network the
  wait does not end, and it survives a restart: a login cut off before
  its first sync waits again on the next start. Once the sync has
  happened the account dir records it, and every later start is
  immediate, offline too.
- A phrase or `accountKey` on a device that already holds the account (its
  wallet or device key, or its data) is not a login: the account opens at
  once. So does `accountId`. The exception is an account whose own login has
  not seen its first sync yet: it keeps waiting, however it is opened.

So a client shows "waiting for sync" while a login waits, rather than
opening before the first sync.
When the account's tech space already exists on a sync node, a phrase
login syncs it and opens even without a sync plan. Without a grant, a
phrase login whose tech space is absent on sync nodes (an account never
pushed to sync nodes, or a phrase for an account that exists nowhere
yet) waits in `login.sync: "plan_required"` until a direct P2P peer
syncs it, an access code is redeemed via `POST /v1/account/access-code`
(which opens with whatever spaces the network/account holds), or
`DELETE /v1/auth/login` cancels; create new accounts with `{}`.

**Ownership gates the verbs.** On a managed server (`02-server.md`
§ Modes) every `POST` and `DELETE /v1/auth` requires the
`X-Any-Control-Token` header — `403 control.forbidden` without it —
so no other local process can log the server into an account or sign
it out. A standalone server takes its own token for them, or none while
tokens are optional (`32-local-auth.md`), and refuses `DELETE /v1/auth`
and an account switch to everyone.

```json
// GET /v1/auth
{ "revision": "…",                           // opaque — see ?wait below
  "authorized": true, "accountId": "A8g1…",
  "mode": "standalone",                       // or "managed" — informative only
  "capabilities": {                           // branch on THESE, never on mode
    "deauthorize":   false,                   // DELETE /v1/auth accepted
    "switchAccount": false,                   // POST /v1/auth {…, replace:true} accepted
    "shutdown":      false,                   // POST /v1/shutdown accepted
    "pair":          true },                  // relay-only device pairing enabled (33-pairing.md)
  "accounts": [                               // wallets on disk — standalone only,
    {"id":"A8tR…","default":true},            //   legacy root wallet.key
    {"id":"A8g1…"} ] }                        //   <root>/<id>/ dirs; [] on managed
```

```json
// GET /v1/auth while a login waits for its first sync
{ "revision": "…", "authorized": false,
  "login": { "accountId": "A8g1…",
             "sync": "offline",                // the tech space: offline | plan_required | syncing | synced | unknown | error
             "networkPeers": 0,                // sync nodes connected
             "localPeers": 0,                  // devices of the account on the local network
             "globalPeers": 0 },               // devices of the account over the internet
  "mode": "managed", "capabilities": { … }, "accounts": [] }
```

`login.sync: "offline"` means nothing the tech space could sync from is
connected, so the wait cannot end yet. `login.deletion` is the
account's deletion state on the network (§ Account → Deletion), present
once the network has answered and refreshed when the state or its date
changes. `GET /v1/health` carries the same
`login` object, with an empty `account`.

**`GET /v1/auth?wait=<revision>` is the long-poll.** `revision` moves
whenever `authorized`, `accountId` or `login` changes, and with the
server's own changes to `accounts`, not with a wallet another process
writes. The call answers as soon as the revision differs from
`wait` — at once for a revision the server does not hold, a restarted
server's included — and otherwise after 25 s with the same reply. To
follow a login, read `GET /v1/auth`, then repeat
`GET /v1/auth?wait=<revision of the last reply>` with a read timeout
above 25 s. A change between two calls is never lost: the next call
answers at once.

A managed server reports `deauthorize`, `switchAccount` and `shutdown`
`true` (`pair` follows `30-global-p2p.md`) and an empty `accounts` list:
it holds no keys, so the client owns the account list (build the picker
from its keystore). Clients read this before rendering any sign-out /
switch / quit / pairing affordance and show each only where its bit is
true.

```json
// POST /v1/auth — mnemonic, accountKey and accountId are mutually exclusive:
{}                                    // create a fresh account (index 1)
{ "mnemonic":"w1 … w12" }             // log in at the default index (1):
                                      // same phrase ⇒ same account
{ "mnemonic":"w1 … w12", "index":0 }  // log in to an anytype-derived account
{ "accountKey":"<base64 32B seed>" }  // log in with a 32-byte Ed25519 account seed
{ "accountId":"A8g1…" }               // select an existing local wallet
                                      //   (standalone only — 400 on managed)
{ "mnemonic":"w1 … w12",
  "replace": true }                   // managed: switch to this account in place
{ "accountKey":"<base64 32B seed>",
  "replace": true }                   // managed: switch with a paired seed

// → 200
{ "accountId":"A8g1…",
  "created": true,        // no local state for this account before the call
  "mnemonic":"w1 … w12" } // ONLY when generated — shown once, back it up

// → 200, a login: the account opens after its first sync
{ "accountId":"A8g1…", "created": true,
  "login": { "accountId":"A8g1…", "sync":"unknown", "networkPeers":0, "localPeers":0, "globalPeers":0 } }

// → 200, the server already runs THIS account (nothing booted)
{ "accountId":"A8g1…", "created": false, "alreadyAuthorized": true }
```

`login` in a reply means the account is not open yet. It carries the
sync state at that instant, usually `unknown`; `GET /v1/auth` follows
it. It also comes with `alreadyAuthorized` when the request names a
login that is still waiting.

**The target account is derived from the request before anything is
decided**, so the reply while an account is running follows one table:

|                          | `{}`                           | same account                      | different account                                                |
|--------------------------|--------------------------------|-----------------------------------|------------------------------------------------------------------|
| standalone, authorized   | `409 auth.already_authorized`  | `200 {alreadyAuthorized: true}`   | `403 auth.not_managed`                                           |
| managed, authorized      | `409 auth.already_authorized`  | `200 {alreadyAuthorized: true}`   | `409 auth.account_mismatch`; with `replace: true` → switch, 200  |

- **Same account never tears down.** On a managed server a retry or
  reconnect is a no-op; on a standalone server it verifies the on-disk
  `wallet.key` (`200` if intact or upgraded on a matching `mnemonic`,
  `404 auth.account_not_found` for `accountId` when missing,
  `409 auth.mnemonic_mismatch` / `auth.account_key_mismatch` for another
  account's wallet, `507 storage.no_space` when disk space runs out on
  upgrade, `500 internal` when missing on a credential post, damaged, or
  otherwise unwritable on upgrade; see `33-pairing.md`).
  `alreadyAuthorized` on a **mnemonic** request also confirms the phrase
  belongs to the running account, so it is safe to persist afterwards.
- **Refusals never echo the derived id** — otherwise the endpoint would
  be a phrase-to-account oracle.
- **Switching is opt-in.** `replace` tears the running engine down
  (every stream ends with `closed{reason: deauthorized}`, see
  `04-events.md`) and boots the target; a boot failure after the
  teardown leaves the server **unauthorized** and returns the boot
  error — re-read `GET /v1/auth`. `replace` is meaningless outside
  managed (the 403 stands), and `replace` with `{}` is
  `400 request.invalid_field`: a fresh account is never a replacement.
- `{}` while authorized is always refused, `replace` or not: minting an
  account must never be a side effect of a stale request.

Custody by mode: **standalone** writes / reads `wallet.key` (restore
mints a fresh device key on this machine); **managed** keeps the
account key in memory for this boot and caches the device key at
`<root>/<accountId>/device.key`, so every later login keeps the same
peerId (`02-server.md` § Modes). In managed mode `created` reports the
first login on this install.

`index` is the account-derivation index and is valid **only with
`mnemonic`** (a selected account's index is baked into its wallet; a
generated one is always the `any` default, 1). Omitted means 1; index
0 is anytype's, passed explicitly to restore an anytype-derived
account. Any `index` without `mnemonic` — including an explicit 0 —
is `400 request.invalid_field`. If the engine fails to boot after this
call created the account dir, the half-created dir is removed, so a
retry starts clean rather than auto-selecting an un-backed account.

**`DELETE /v1/auth`** (managed, control token) tears the engine down —
streams end with `closed{reason: deauthorized}`, in-flight requests
drain — and leaves the listener up in the unauthorized state; `204`,
idempotent. A client must then delete its stored credential, or the
account is not actually signed out on that device. A standalone server
answers `403 auth.not_managed`: sign out by stopping it.

**`DELETE /v1/auth/login`** discards a login that waits for its first
sync; it is how a client cancels the wait, in either mode (a managed
server needs the control token). It ends the login and removes what the
login made on this device: the account dir with its keys, data and
state. The login never opened, so nothing is lost: an account opens
only after `login.json` says `complete`. The server stays up
unauthorized, a standalone one no longer lists the account, and the
same phrase is a login from nothing again. `204`. It acts on the login
that is waiting in this server: with no account running it answers
`204` and removes nothing, so a client calls it while `GET /v1/auth`
reports `login`. An account that is open is never discarded
(`409 auth.already_authorized`), and a first sync that lands during the
call either opens the account, with that `409`, or loses to the
discard. `409 auth.login_not_discardable` when the waiting login does
not live in an account dir of its own (an explicit wallet path, data
flat at the root), its `login.json` cannot be read, or the device
already has its row in the account's device registry (a server that
predates the login state opened the account here; a registry that
cannot be read counts as such): such a dir may hold an account that was
open, so the server removes nothing and the login keeps waiting. A removal that fails part way (`500 internal`; or
`409 auth.account_in_use` while a request of an earlier session still
holds the dir) ends the login and leaves a dir that still reads as a
waiting login, never as an open account.

Errors: `503 auth.login_pending` (on every guarded route but
`DELETE /v1/account/deletion` and `POST /v1/account/access-code` while
a login waits for the account's first sync; `GET /v1/auth` reports the
wait),
`400 auth.bad_mnemonic` (BIP-39 validation),
`400 auth.bad_account_key` (`accountKey` is not valid base64 of a 32-byte Ed25519 seed),
`400 request.invalid_field` (mnemonic/accountKey/accountId combined,
an empty or null credential field with no other credential, index without
mnemonic, `replace` without a credential, `accountId` on a managed server —
companion empty/null values are ignored when one non-empty credential is
supplied),
`403 control.forbidden` (managed, token missing or
wrong), `403 auth.not_managed` (standalone: a different account, or
`DELETE /v1/auth`), `409 auth.account_mismatch` (managed: a different account
without `replace`), `409 auth.login_not_discardable` (above),
`409 auth.already_authorized` (`DELETE /v1/auth/login` on an open
account; `{}` while
authorized), `404 auth.account_not_found` (accountId without a local
wallet), `409 auth.account_in_use` (another process holds that
account's single-instance lock, `details.pid` naming it when known, or
a request of its previous session in this process still holds its
resources), `409 auth.mnemonic_mismatch` (existing wallet file
disagrees with the supplied phrase/index), `409 auth.account_key_mismatch`
(existing wallet file disagrees with the supplied `accountKey`), `400 auth.passkey_required`
(encrypted wallet — the passkey still comes from the configured env
var, never the request body), `500 auth.device_key_corrupt` (managed:
the account's cached `device.key` is unreadable; it is never re-minted
silently — remove the file to mint a new device identity, which
registers this install as a new peer), `409 auth.network_mismatch` (the
account's data belongs to another any-sync network than the server is
configured for; `details.pinned` / `details.configured` carry both
network ids — start the server with the matching nodeconf, keeping one
data root per network; `02-server.md` § Startup — on a `replace` switch
it is decided before the running account goes down, so that account
stays up), `500 auth.network_pin_corrupt` (the account's `network.json`
is unreadable; remove it and start the server on the account's network,
which the next boot pins again), `500 sdk.store_corrupt` (the account's
SDK store `sdk.db` has a broken header or a page that fails its
checksum while opening, in the quick check on a dirty
open or a later read; it is never repaired in place — remove `sdk.db`
and the files named after it from the account's `sdk/` dir and boot again: the SDK replays the
synced trees into a fresh one; what lived only in `sdk.db` is lost:
the local store, local-scope values and the files bookkeeping — durable
files download again, files not yet durable are gone),
`507 storage.no_space` (the device has no disk space left; free space
and retry), `503 server.shutting_down` (server is shutting down). A search index this build refuses is removed and rebuilt
by the boot itself (`13-index.md`); only a rebuild that fails is
reported, as `500 internal` (`507 storage.no_space` when the disk is
full).

### Account

| Method | Path                         | Purpose                                |
|--------|------------------------------|----------------------------------------|
| GET    | `/v1/account`                | own id, `techSpaceId`, metadata        |
| PUT    | `/v1/account/metadata`       | `Account.UpdateMetadata` (name, description) |
| PUT    | `/v1/account/icon`           | `Account.SetIcon` — raw image body     |
| GET    | `/v1/account/icon`           | `Account.OpenIcon` — raw bytes          |
| DELETE | `/v1/account/icon`           | `Account.DeleteIcon`                   |
| POST   | `/v1/account/access-code`    | redeem an alpha invite code (any-invite) |
| GET    | `/v1/account/limits`         | `Account.Limits` — storage pool, shared-spaces limit, child-spaces limit |
| POST   | `/v1/account/deletion`       | `Account.RequestDeletion` — delete the account from the network |
| DELETE | `/v1/account/deletion`       | `Account.RevertDeletion` — cancel a pending deletion |

`GET /v1/account` → `{id, techSpaceId, metadata?, deletion?}`, for a key
without full access `{id, metadata?}`. `metadata`
(`{name?, description?, iconCid?}`) is the locally stored profile,
omitted when none was written. `techSpaceId` is the account's tech
space, the `:spaceId` for account-level bundles (§ Bundles → Tech-space
bundles); it never appears in `GET /v1/spaces`. `deletion` is the
account's deletion state on the network (**Deletion** below).

```json
// PUT /v1/account/metadata
{ "name":"Alice",
  "description":"writer, reader, occasional debugger" }
// → 204
```

The SDK persists the bytes to the local tech-space and pushes them to
identityRepo, so the new profile becomes visible in every space the
caller is a member of without further per-space writes (read it back
via `GET /v1/spaces/:id/members/me`). Identity-repo profile writes are
ungated and publish immediately even without a sync plan; if a node
refuses the push for lack of a grant, the local write still succeeds
(`204`) and the SDK republishes the profile once a sync grant is
acquired. At least one of `name` /
`description` must be set; an all-empty body returns
`400 request.missing_field`. The body replaces both fields (an absent
one is cleared). `iconCid` is read-only on this route
(`400 request.invalid_field`): the avatar is a file, and this write
leaves the stored one untouched. A NUL byte in either field is
`400 request.invalid_field`.

**Avatar.** `PUT /v1/account/icon` takes the image as the raw request
body. Its type is read from the bytes alone — the `Content-Type`
header is not trusted — and must be one of the raster formats PNG,
JPEG, GIF, WebP, AVIF, HEIC, HEIF, BMP, ICO, TIFF or JXL (animated
variants included; SVG can carry script and is refused): `415 account.icon_not_image` otherwise, `400 request.missing_field` for an empty body, and
`413 account.icon_too_large` past the 1 MiB cap. `?name=` is the stored
file name. The reply is the profile with the new `iconCid`, the
image's content address — the value the directory and members rows
carry once the profile resolves, and the key for an avatar cache (a
new image is a new cid). The SDK stores the file in the account's tech
space and publishes the profile with the avatar reference only once
the file's network backup is confirmed, so a contact never holds a
reference it cannot fetch; until then contacts see no avatar, so a
replacement shows as a short gap rather than the old image.

```
PUT /v1/account/icon?name=me.png
Content-Type: image/png
<raw bytes>
→ 200 { "name":"Alice", "iconCid":"bafy…" }

GET /v1/account/icon       → 200 image bytes (Range/206); 404 account.icon_not_found; 409 file.not_available
DELETE /v1/account/icon    → 204 (no-op without one)
```

`GET /v1/account/icon` (`Account.OpenIcon`) serves the own image.
`409 file.not_available` is the state of another device of the same
account that has synced the profile row but not yet the avatar's file
row or its bytes; it also answers a read that fails before the
response starts, since the bytes exist and a retry fetches them. A
fetch that fails while the body is streaming cuts the response like
any file download: resume with `Range`.

Avatar responses — own and a contact's — carry the type the bytes
themselves declare (a non-image serves as `application/octet-stream`),
`X-Content-Type-Options: nosniff` and a `Content-Security-Policy` that
forbids every load: the bytes were chosen by another account and must
never run as a document on the API origin. Both `GET` routes take a file
link, `?sig=`, instead of a token (`docs/32-local-auth.md` § File links).

**Access codes.** `POST /v1/account/access-code {"code": "K7QX-4MDP-…"}`
signs `{purpose, ownerAnyId, code, ts}` with the account key and posts it to
the invite service configured as `access.redeemUrl` (docs/05-config.md;
the production service by default on the embedded production network);
the key never leaves the server and the client never talks to that
service. `200 {"status": "accepted", "redemptionId": "…"}` means the
limits grant is on its way (and prompts the SDK to poll for the new
sync-grant receipt; the route also answers while a login waits for its
first sync); `"already_redeemed"` means this account redeemed a code
before (nothing consumed). Refusals are relayed as `access.*` errors
(docs/06-errors.md) with the service's own code in `details.code`;
`409 access.disabled` when no `redeemUrl` is configured;
`503 server.unavailable` if a waiting login is cancelled before the invite
service is called (if cancelled while the service call is in flight, the
service's `200` answer is still returned without starting grant polling).

> **Profiles are encrypted.** The bytes pushed to identityRepo are
> encrypted with an account-derived key that is shared with a contact
> only through an already-encrypted channel — a shared space's ACL
> metadata, a 1-1 invite, or the key rows the two participants of a 1-1
> write inside their space. A peer who has not yet received the key sees
> the account **id only**, with `name` / `description` / `iconCid` empty,
> until the key arrives and the SDK's background fetch resolves the
> profile. Clients must tolerate an empty name everywhere a contact
> profile surfaces (members list, identities directory).

**Limits.** `GET /v1/account/limits` (`Account.Limits`) is what the
network grants the account:

```jsonc
{
  "storage": {                      // the account's file-storage pool
    "limitBytes": 1073741824,       // the cap; 0 = the network grants no storage
    "usageBytes": 52428800,         // durable bytes in spaces this account owns + its own uploads in 1-1 spaces
    "fetchedAt":  "2026-08-20T17:06:40Z"
  },
  "sharedSpaces": {
    "limit":     3,                 // shared spaces the account may own
    "fetchedAt": "2026-08-20T17:06:40Z"
  },
  "childSpaces": {
    "limit":     10,                // child spaces the spaces this account owns may have together
    "fetchedAt": "2026-08-20T17:06:40Z"
  }
}
```

The file nodes answer `storage`, and the coordinator answers
`sharedSpaces` and `childSpaces` together. The server keeps each answer
on the device, and `fetchedAt` says when the network gave it. Requests
a few seconds apart share one answer.

`childSpaces.limit` is a limit of its own, apart from `sharedSpaces`: it
counts the children of all the spaces the account owns, whoever created
them (§ Child spaces). A child past it is refused with
`refusal: "child_limit_reached"`, and it is the owner of the parent who
reads the number here, not the member who created the child.

The network's limit of spaces for one account is not in this answer. A
child its creator pushes while at that limit holds
`refusal: "space_limit_reached"` (§ Child spaces).

A request waits for the network at most five seconds, and not at all
while the network is failing or slower than that, so give it a longer
timeout than five seconds. A part the network has not answered is its
last answer. A part is omitted when the network never answered for it
on this device: a device that has never been online, or runs with no
network, reads `{}`. `storage` is also omitted on a network that has no
file nodes or keeps no account pool, and `childSpaces` while the
coordinator gives no such limit. An unreachable network is never an
error: the route answers `200` offline.

On shared, personal, and other non-1-1 spaces, every durable file is
charged to the **space owner's** pool regardless of which member uploaded
it (files uploaded as a participant in spaces owned by others do not draw
from this account's pool), and transferring ownership moves the space's
counted file usage to the new owner; on 1-1 spaces, each member's uploads
draw from their own pool. The network accounts the pool on its own
schedule: a new grant, finished backup, or ownership transfer shows some
minutes later. A file the charged pool has no room for stays `limited`
(docs/17-files.md § Durability states) until the pool grows or files are
deleted.

**Deletion.** `POST /v1/account/deletion` (`Account.RequestDeletion`)
asks the network to delete the account, and
`DELETE /v1/account/deletion` (`Account.RevertDeletion`) cancels the
request while it is pending. Both answer the deletion state, which
`GET /v1/account` carries as `deletion`:

```jsonc
{
  "state":     "pending",               // active | pending | deleted
  "deleteAt":  "2026-09-19T17:06:40Z",  // when the network deletes the data; only while pending
  "fetchedAt": "2026-08-20T17:06:40Z"   // when the network gave this answer
}
```

- A request moves every space the account owns to pending deletion
  until `deleteAt`; the network sets the period. Spaces the account
  only joined are not touched.
- Nothing changes on the device, and the request does not sign out.
  Local reads and writes keep working. Until a revert the network may
  stop syncing the spaces the account owns: it refuses their ACL
  changes (`409 acl.space_deleted`, § ACL operations) and does not
  register a space the account creates meanwhile, and a sync node
  refuses a pending space it has to load. After a revert a node may
  take about a minute to serve such a space again. A child space
  created meanwhile under an organization the account owns is the
  exception: it reads `refusal: "parent_deleted"` and stays refused
  after the revert until `POST /v1/spaces/:spaceId/retry-push` on a
  device that holds it (§ Child spaces).
- After `deleteAt` the network deletes the data and the state reads
  `deleted`. The server then offloads those spaces on every device
  that holds them, members' devices included. The account's derived
  spaces and its tech space stay on a device until the host removes
  the account dir.
- The state is the network's last answer, kept on the device. The
  server reads it at boot, every five minutes, and on a request or a
  revert, so `GET /v1/account` never waits for the network and serves
  the state offline. `deletion` is omitted while the network has never
  answered on this device. A change publishes `account.deletion` on
  the event bus (docs/21-events.md).
- A login from a device that holds nothing of the account ends once a
  sync node serves the account, and a node may refuse an account
  whose deletion is pending. While the login waits, `GET /v1/auth`
  reports the state as `login.deletion` and
  `DELETE /v1/account/deletion` answers: the revert needs the account
  key, not the account's data. A login that ends while the deletion
  is pending opens the account with `deletion.state: "pending"`.
- A managed server takes both writes only with the control token
  (`403 control.forbidden`).

Errors: `409 account.deletion_pending` (a request while one is
pending), `409 account.deletion_not_pending` (a revert with none
pending), `409 account.deleted` (either, once the network has deleted
the data), `409 account.not_on_network` (either, for an account the
network has never registered: it holds nothing of it),
`409 space.has_children` (a request while a space the account owns
holds a child space of another account; nothing is changed: delete
those children or hand their organizations to another owner, then ask
again, § Child spaces),
`503 account.network_unavailable` (the network did not complete the
call; the server answers within about a minute, so give the request a
longer timeout; the network may still have taken the call, so read the
state before retrying: `deletion` on `GET /v1/account`, or `login.deletion`
while a login waits), `503 server.unavailable` (a revert during a
waiting login that ended mid-call; retry).

### Identities (account-global directory)

| Method | Path                          | Purpose                              |
|--------|-------------------------------|--------------------------------------|
| GET    | `/v1/identities`              | `Identities.List` — every known id   |
| GET    | `/v1/identities/:identity`    | `Identities.Get` (404 when unknown)  |
| GET    | `/v1/identities/:identity/icon` | `Identities.OpenIcon` — the avatar, raw bytes |
| GET    | `/v1/identities/subscribe`    | `Identities.Subscribe` (SSE)         |

The directory is the account-global, device-local cache of **every
account identity this account has encountered** — across spaces, 1-1s,
and inbox invites. It is the place to resolve a display name/icon for an
identity you only hold an id for (a chat message `creator`, a 1-1 peer).
Account-scoped — these routes sit outside the `:spaceId` group.

```json
// GET /v1/identities → 200
{ "identities": [
    { "identity":"A5k…",
      "name":"Alice", "iconCid":"bafy…",
      "spaceIds":["bafyspace1…","bafyspace2…"] } ] }
```

Each row carries the last resolved profile (`name` / `description` /
`iconCid`, omitted until resolved — see the encryption note above) and
`spaceIds`, the set of spaces where the identity is currently seen
(pruned when you leave/offload a space). The synced decryption key behind
each row is **never** exposed: the directory strips it, and the SDK's
`identityKeys` rows on a 1-1's index object — where the two participants
publish theirs — are refused on every per-object read (`/query`,
`/query/subscribe`, `/aggregate`, `/history`) with
`400 request.invalid_field`.

**Avatars.** `GET /v1/identities/:identity/icon` serves the image a
directory row's `iconCid` names: the bytes are fetched by content
address through the network's public read path and decrypted with the
key sealed in the identity's profile — the reader never joins the
owner's space. The response is the image (type from the bytes,
`Range`/206, `nosniff`, a load-forbidding CSP; see § Account).
`404 identity.icon_not_found` when there is no usable avatar (unknown
identity, a profile that names no avatar, a cid written before avatars
were files, or an object over the 1 MiB cap, which is refused unread);
`409 file.not_available` while the bytes cannot be fetched — no public
read base on this network, a stale reference after the owner replaced
or removed the avatar, a transport failure — retry later. Key an
avatar cache on `iconCid` and refetch when an `updated` frame changes
it. A members row carries the same `iconCid` once the identity's
profile resolves. The own id answers from the account's own avatar
file, like `GET /v1/account/icon`, with its `409` while another
device's upload has not reached this one.

**The directory carries no rights.** Roles
(`owner`/`admin`/`writer`/`reader`) are per-space and live on the members
list (`GET /v1/spaces/:id/members`), which is the authoritative roster.
To show an identity's role you read the members list of the relevant
space; there is no cross-space role rollup. See
[clients §8](08-clients.md) for the members-vs-directory recipe.

`GET /v1/identities/subscribe` streams directory changes as
`event: identities` frames carrying `{added, updated, removed}` batches
(same `ready` → … → `closed` envelope and reason set as the sync-status
streams — see [events](04-events.md)).

### Spaces

| Method | Path                            | Purpose                             |
|--------|---------------------------------|-------------------------------------|
| POST   | `/v1/spaces`                    | `Service.Create`, an organization with `spaceType: "any.organization"`; `Service.CreateChild` with `parentSpaceId` |
| GET    | `/v1/spaces`                    | `Service.List` → `{spaces: [SpaceInfo]}` (active-only by default, see note) |
| POST   | `/v1/spaces/query`              | `Service.Query` (spaces dataset) snapshot |
| POST   | `/v1/spaces/query/subscribe`    | `Service.Query` (spaces dataset) subscribe (SSE) |
| GET    | `/v1/spaces/:spaceId`           | `Space.Info`                        |
| PATCH  | `/v1/spaces/:spaceId`           | `Space.SetMetadata`                 |
| PATCH  | `/v1/spaces/:spaceId/settings`  | `Spaces().SetSettings` — account-private settings |
| POST   | `/v1/spaces/:spaceId/sync`      | `Space.SyncHeads`                   |
| POST   | `/v1/spaces/:spaceId/retry-push` | `Service.RetryPush` — ask again for a refused child (§ Child spaces) |
| GET    | `/v1/spaces/:spaceId/children`  | `Service.Children` — the children of a parent |
| GET    | `/v1/children/:childId/members` | `Service.ChildMembers` — a child from the parent side (§ Child spaces) |
| POST   | `/v1/children/:childId/acl/remove` | `Service.RemoveChildMembers`     |
| POST   | `/v1/children/:childId/acl/ownership` | `Service.ChangeChildOwner`    |
| DELETE | `/v1/children/:childId`         | `Service.DeleteChild`               |
| DELETE | `/v1/spaces/:spaceId`           | `Service.Delete`                    |
| POST   | `/v1/spaces/join`               | `Service.Join`                      |
| POST   | `/v1/spaces/one-to-one`         | `Service.OneToOne` — open a 1-1 (direct) space |
| POST   | `/v1/spaces/one-to-one/register-incoming` | `Service.RegisterIncoming` — out-of-band incoming |
| POST   | `/v1/spaces/:spaceId/one-to-one/accept`   | `Service.AcceptOneToOne`            |
| POST   | `/v1/spaces/:spaceId/one-to-one/decline`  | `Service.DeclineOneToOne`           |
| POST   | `/v1/spaces/:spaceId/invite/accept`       | `Service.AcceptInvite` — direct-add invite |
| POST   | `/v1/spaces/:spaceId/invite/decline`      | `Service.DeclineInvite`             |
| POST   | `/v1/spaces/:spaceId/search`    | local search index (no SDK method — see below) |

`POST /v1/spaces` takes `{name?, description?, iconCid?, spaceType?,
anySpaceType?, parentSpaceId?}` → `201 SpaceInfo`. `spaceType` names the
type of the space, which is in its immutable header: `any.space`, also
when empty, or `any.organization`, a space that can have child spaces
and has no guest role (§ Child spaces). With `parentSpaceId` the space
is created as a child of that organization, of type
`any.organization.space`, and `spaceType` is that type or empty. Any
other value is `400 request.invalid_field`.

**`anySpaceType` says what the account uses a space for.** It is a
lowercase slug of at most 64 characters (`[a-z0-9][a-z0-9._-]*`;
anything else is `400 request.invalid_field`,
`details.field: "anySpaceType"`), given at create; the
server writes it on the account's derived agent space (§ Derived
spaces), and no route changes it afterwards. An organization and a
child take it like any space: the tag of a child is the creating
account's own, and a child takes none from its organization.
`SpaceInfo.anySpaceType`
reads it back on every space route and in the list; a space the account
gave no use omits it. The raw rows of `POST /v1/spaces/query[/subscribe]` carry it
as `settings.anySpaceType`, and a query filters on that path. The value
is the account's own: it is stored on the account's row of the space in
the tech space, syncs across the account's devices with the space list,
is readable before the space itself has loaded, and is never visible to
the space's other members. A device on an older `any` keeps the value
and reads it once it updates; until then it lists it inside `settings`,
and a settings patch there can change it.

**The account's agent space carries `anySpaceType: "bao"`.** A client
finds it in the space list: the active row with that value. With more
than one, a regular space comes before a derived one (`derived: true`),
and among regular spaces the earliest `createdAt` wins (the lower `id`
on a tie). A client applies the rule to the list as it changes, so its
choice moves when a row that comes first arrives. With no such row the
account has no agent space, and the client creates it with
`POST /v1/spaces {"name": "Bao", "anySpaceType": "bao"}`, which works
with no network: the space index is written with the space, so its
bundles work at once (§ Bundles). Creating is an explicit act: the
create-account flow, or a user's "set up" action on an account that has
no such space — never a boot step. A device that logged in has synced
the space list once (§ Auth), so a list without such a row means no
device had set one up by then, or the server is about to mark the
account's derived space (below). On a later start the list is what the
device held when it stopped: the account opens without waiting for the
network, and a row another device created meanwhile arrives with the
tech space's next sync. So a client offers the create only while the
list has no such row and the tech space has completed its initial read
(`state: "synced"` on `GET /v1/spaces/<techSpaceId>/sync-status`,
§ Sync status — or, on an ungranted account where
`state: "plan_required"` appears as soon as a peer connects, before
pulling, and never reaches `"synced"`, only after waiting for a pull
attempt via `POST /v1/spaces/<techSpaceId>/sync` (`204`) or a non-zero
`lastSyncedAt`; both are best-effort readiness hints rather than strict
proof the full list arrived if peers failed or updates are still queued,
never merely on entering `"plan_required"`), and keeps watching the
list: a row from a device that was offline (or had not pushed without a
sync plan) can still arrive.

An account that set up its agent space as the derived `bao` space keeps
it (§ Derived spaces). The server writes the value on that space's row
shortly after the account starts or the row arrives, so a list read at
that moment can show the row without it. While the device holds that
space, the create answers `409 space.derived_exists` and creates
nothing; `details.spaceId` names the space.

**`Service.Derive` / `DeriveId` are not exposed.** A client-supplied
seed would mint a *permanent* space (derived spaces cannot be deleted)
and invite silent seed collisions between consumers.

**`DELETE` is a real, offline-first deletion.** It has two halves. The
local half is the same for every space: the SDK writes the synced
`remoteStatus=deleted` tombstone (propagates to the account's other
devices) and offloads all local state (watchers, the any-sync space,
the per-space CRDT collections and DB file — disk is reclaimed even
offline; on a partial sweep failure the storage file is kept and the
next boot retries). The network half is the signed
`coordinator.SpaceDelete`, and it is the owner's: deleting a space the
account does not own offloads it locally and sends nothing. A
background reconciler sends a delete the call did not, now (if online)
or on a later tick. It also runs inbound — spaces the coordinator
reports gone (deleted on another device, or an owner deleted a space
you joined) are offloaded locally on the next poll.
**Derived spaces are refused** with `409 space.derived_undeletable`
(§ Derived spaces); an id the account doesn't know is
`404 space.not_found`.

**The delete of an organization needs the network.** An organization
is deleted after its child spaces, so the delete of one the account
owns, or whose owner this device does not know, is settled before
anything is written. A device does not know the owner of an
organization it never loaded: the row's `ownRole` reads `none` there,
also when the account is only a member of it.

- a child in the account's own space list refuses it with no network;
- otherwise the signed delete is sent on the call path, and the call
  waits for the coordinator at most five seconds.

`409 space.has_children` when a child is left: one of the account's own
list, or one the coordinator holds, the children the account is no
member of and the ones still in deletion included. `details.childSpaceId`
names a child of the account's own list when it holds one; the
coordinator's refusal names none.

`204`, with the row deleted and the local copy removed, only after an
answer that settles the delete: the coordinator accepted it; or it does
not know the space, which was never pushed and has no children there;
or it holds another account as the owner, and the account leaves the
organization; or it holds the space as deleted or in deletion.

`503 network.unreachable` for any other outcome: the coordinator was
not reached, gave no answer in that time, or failed.

On `409 space.has_children` nothing is changed, local or remote: the
call is made again once the children are gone. On
`503 network.unreachable` nothing is written on this device: the row
and the local copy stay. The deletion can be pending on the network all
the same, when the coordinator took the delete and its answer was lost.
Nothing repeats the call: repeat it. The next `204` means the delete is
done: the coordinator took it, or answered that the space is in
deletion already. Another `503 network.unreachable` means it still gave
no answer. A delete the coordinator took that is not repeated completes
by itself once the coordinator reports the space deleted.

The delete of any other space the account is a member of returns `204`
with no network round trip on the call path: a space of type
`any.space`, an organization whose live ACL (when loaded) or row shows
the account as an admin, a writer or a reader, a child, a one-to-one
space, a guest copy. On a `joining` row the call is a withdrawal of the
join request (§ Invites).

**`GET /v1/spaces` defaults to active spaces only.** The tech-space row
is never physically removed — it stays in `Service.List` with
`status:"deleted"` as a **tombstone** — so the raw list accumulates
dead rows even though their storage is reclaimed. A joined space leaves
that state when the account joins it again (§ Invites). Pass
`?status=all` for every status, or `?status=<value>` for one (e.g.
`deleted`). `POST /v1/spaces/query[/subscribe]` is unaffected — it
returns the raw tech-index rows. Consumers that keep derived per-space
state (UI caches) watch `POST /v1/spaces/query/subscribe` and purge on
the row's status change; the server's own search indexer does this.

**A deleted id still reads `200`.** `GET /v1/spaces/:spaceId` on a
tombstone returns the row with `status:"deleted"`; only an id the
account never knew is `404 space.not_found`. Every write and every
space-scoped surface on a tombstone (objects, search, members, …) is
`409 space.deleted`. Branch on `status`, not on the status code — a
client keyed on `200` treats a deleted space as live.

**`GET /v1/spaces/:id` materializes only active spaces.** A non-active
row (joining / one_to_one_pending / one_to_one_declined / invite
statuses / deleted) is served straight from the tech-space index —
plain row `SpaceInfo`, no `spaceIndexObjectId`, nothing loaded.
Materializing a pending row would download the space before it was
accepted (the SDK's load path falls back to a network pull when local
storage is missing).

`SpaceInfo` carries a `spaceIndexObjectId` field: the deterministic id
of the in-space `spaceIndex` derived object that owns this space's
metadata. Stable across peers and restarts — clients attach a
`POST /v1/spaces/:id/objects/query/subscribe` stream filtered on this
id to live-update name / description / icon. `POST /v1/spaces` and
`GET /v1/spaces/:id` on an active space populate it; `GET /v1/spaces`
fills it on active rows only.

`SpaceInfo.createdAt` (RFC 3339) is the **added-to-account** time,
stamped when the tech-space row is created — at create for the author,
at join for a joiner. Immutable once stamped. A row without a stamp
reports the zero time (`0001-01-01T00:00:00Z`) — treat it as
"unknown". The stamp is per-device, so the account's devices can
disagree by a few seconds — good for ordering, not for equality checks.

`SpaceInfo` also carries `spaceType` and `author`. `spaceType` is the
**app-level classification** tag (read from the in-space `spaceIndex`),
distinct from the on-wire header `type`: a 1-1 space reports
`spaceType:"any.onetoone"`, a created space its header type, and a
derived space the free-text tag its application chose — use it to tell
direct chats from regular spaces client-side. `type`, not `spaceType`, tells an
organization or a child space. A filter of the space list on
`type:"any.space"` matches neither: a list of all three names them,
`{"type": {"$in": ["any.space", "any.organization", "any.organization.space"]}}`.
A row whose join or invite is not accepted yet has no `type`, so a
filter on `type` leaves it out; the server sets `type` when the space
first loads, which it does by itself on acceptance.
`author` is the
space owner's account identity, resolved best-effort from the ACL (empty
when the ACL isn't loadable) — except on a 1-1, where the owner slot is a
synthetic shared key nobody holds, so `author` carries the **other
participant** instead (each side sees its counterpart — use it for "chat
with X", not for "who created this"). Both are omitted when empty.

`SpaceInfo.ownRole` is the caller's own role in the space — `owner` /
`admin` / `writer` / `reader` / `guest` / `none` — mirrored from ACL
state by the SDK onto the tech-space row: one mirror pass when the
space loads, then one per applied ACL record (grants, permission
changes, removals), so a demotion by another peer lands as a row
update. A plain row field like `push`: `GET /v1/spaces` list rows
carry it, and the raw rows on `POST /v1/spaces/query[/subscribe]`
stream role changes live. Use it to gate role-dependent UI straight
from the space list — no per-space `GET …/members/me` fan-out.
Two caveats: `"none"` doubles as "not mirrored yet" (a space this
device hasn't loaded, a pending join, a tombstoned row) — treat it as
"unknown / no access", with
`GET /v1/spaces/:spaceId/members/me` as the authoritative per-space
read when it matters. And on a 1-1 space both participants report
`writer` (the ACL owner slot is a synthetic shared key nobody holds),
so don't gate owner-only actions on `ownRole == "owner"` for
`spaceType:"any.onetoone"` rows.

`SpaceInfo.settings` is the **account-private, client-owned** per-space
settings object (free-form single-level keys, scalar values) — written
per key via `PATCH /v1/spaces/:spaceId/settings` (§ Per-space
settings), synced across the account's own devices through the tech
space, never visible to other members. `anySpaceType` is never among
its keys. Omitted when it holds no key.

`SpaceInfo.push` is the space's push-notification key material —
`{spaceKey, encKey, encKeyId}`, mirrored from ACL state by the SDK so
mobile clients can cache it and decrypt push payloads while `any` is
not running. A plain row field, so `GET /v1/spaces` list rows carry it
too, and the raw rows on `POST /v1/spaces/query[/subscribe]` stream
rotations live (`encKey`/`encKeyId` change when the ACL read key
rotates). Omitted until the SDK's per-space mirror has run — e.g. a
joiner whose access is still pending. Full receiver contract — cache
rules, keystore placement, decrypt steps — in docs/20-push.md
§ Receiver-side keys.

`SpaceInfo.parentSpaceId` and `SpaceInfo.refusal` describe a child
space (§ Child spaces): the parent it was created under, and what the
coordinator refused for it. Both are plain synced row fields, omitted
when empty: list rows carry them, and the raw rows on
`POST /v1/spaces/query[/subscribe]` stream a refusal being set and
cleared.

`SpaceInfo.upgradeRequired` (`true` when set, omitted otherwise) marks a
space containing changes written by a newer release: reads keep serving
and other spaces stay editable, while synced writes in that space answer
`409 sdk.crdt_version_newer` (`details.scope: "space"`,
`details.spaceId`) until the server is upgraded. Present on
`GET /v1/spaces`, `GET /v1/spaces/:spaceId`, and
`POST /v1/spaces/query[/subscribe]` (updating live over the space-list
stream). Clients must suppress automatic background writes (such as chat
read markers) in an `upgradeRequired` space instead of toasting or
retrying `409` in a loop.

#### Derived spaces

A derived space is a per-account space whose id is computed from the
account keys and a fixed seed: the same account resolves the same
spaceId on every device. `any` knows a small **embedded registry** of
them (`internal/server/derivedspaces.go`; seeds follow the
`any/space/<name>/v1` convention) — one entry: `bao`, the agent space
of an account that set it up as a derived space.

- **The server creates no derived space,** and no route derives one. A
  new account's agent space is a regular space with
  `anySpaceType: "bao"` (above).
- **The server marks the account's derived `bao` space.** When this
  device holds a row of that space with no `anySpaceType`, the server
  writes `anySpaceType: "bao"` on it (`Service.SetAnySpaceType`): when
  the account starts, and when the row arrives from another device. It
  needs no network. The value and the row are the same on every device,
  so marking on several devices is safe. A deleted row and a row that
  already carries another value are left as they are. The account's
  devices find the space by that value; a regular space with the value
  comes first (above).
- **No second agent space next to it.** While this device holds a row
  of the derived `bao` space that is not deleted and carries `bao` or
  no value, `POST /v1/spaces` with `anySpaceType: "bao"` writes the
  value on a row that lacks it and answers `409 space.derived_exists`
  (`details: {anySpaceType, spaceId}`).
- **Derived spaces are permanent.** `DELETE /v1/spaces/:spaceId`
  refuses them with `409 space.derived_undeletable` — the
  deterministic id means delete + re-derive would replace history, and
  the sticky deleted tombstone would wedge the well-known id for the
  account's lifetime. Enforcement is layered: the server pre-checks the
  boot-resolved registry ids (covers ids the account has no row for),
  the SDK refuses rows carrying the synced `derived` flag
  (`space.ErrIsDerivedSpace`), its space-index handler drops
  `remoteStatus=deleted` writes on flagged rows from any peer, and its
  deletion reconciler exempts them. `SpaceInfo.derived` surfaces the
  flag.
- **Derived spaces are not shared.** A derived space belongs to its
  account alone: invite create, the guest key and a direct add answer
  `409 space.derived_unshareable`.
- `spaceType` is `any.space` — derived spaces are ordinary spaces in
  every other respect (datasets, search).

#### One-to-one (direct) spaces

A **1-1 (direct) space** is shared by exactly two identities, derived
deterministically from both account keys: both peers compute the *same*
spaceId (order-independent), the same immutable ACL (both as writers), the
same read key — there is **no owner/invite handshake** at the crypto
layer. The peer's account identity is the `id` from their `GET
/v1/account`, exchanged out-of-band. Authoritative SDK contract:
[`docs/13-one-to-one-spaces.md`](https://github.com/anyproto/any-sync-sdk/blob/main/docs/13-one-to-one-spaces.md).

```
POST /v1/spaces/one-to-one                  { otherIdentity }              → 201 SpaceInfo
POST /v1/spaces/one-to-one/register-incoming { peerIdentity, displayHint? } → 204
POST /v1/spaces/:spaceId/one-to-one/accept                                  → 200 SpaceInfo
POST /v1/spaces/:spaceId/one-to-one/decline                                 → 204
```

Because the ACL is immutable (nothing to accept *cryptographically*),
"approve incoming" is a **local SDK gate** governing whether *this device*
materializes and syncs the derived space — surfaced as space `status`
values, not ACL operations:

- **Initiate / accept-by-peer** — `POST /v1/spaces/one-to-one`
  (`Service.OneToOne`). Derives the space and activates it immediately
  (implicit self-approval → `status:"active"`). Idempotent; overrides a
  prior local decline (un-decline). Returns 201 with the `SpaceInfo`
  (`type`/`spaceType` = `any.onetoone`). `400 request.missing_field`
  when `otherIdentity` is empty; `400 request.invalid_field` for an
  undecodable identity or self-pairing (`details.reason:"self"`).
- **Incoming → pending.** When a peer reaches out, the other side learns
  of it one of two ways: (a) automatically, via the SDK's coordinator
  **inbox notifier** (auto-started in `sdk.Open`, see `docs/02-server.md`),
  or (b) out-of-band, by the app calling `POST
  /v1/spaces/one-to-one/register-incoming` with the peer's identity (+ an
  optional `displayHint` `{name, description, iconCid}` for the UI). Either
  way a **device-local** row appears with `status:"one_to_one_pending"`
  and **no storage materialized**. `register-incoming` is idempotent
  (no-op if a row already exists) and returns 204.
- **Accept** — `POST /v1/spaces/:spaceId/one-to-one/accept`
  (`Service.AcceptOneToOne`). Approves a pending row by space id (the peer
  identity is read off the row, so the caller needn't re-derive it),
  materializes + activates it. Equivalent to re-running `OneToOne(peer)`;
  idempotent. Returns 200 with the activated `SpaceInfo`.
- **Decline** — `POST /v1/spaces/:spaceId/one-to-one/decline`
  (`Service.DeclineOneToOne`). Writes a **synced sticky** marker
  (`status:"one_to_one_declined"`) suppressing the request on every device;
  it never auto-resurfaces. A later explicit `POST /v1/spaces/one-to-one`
  overrides it. Returns 204.

**The friend's profile becomes decryptable on both sides.** Identity
profiles are encrypted with a per-account metadata key. For a 1-1 the
inbox invite carries the initiator's key to the receiver (so a pending
row can show "Alice wants to chat"), and each participant publishes its
own key inside the space on its first load of the 1-1 (the SDK's
`identityKeys` rows on the space's index object); the rows cross once
both sides have materialized the space, so the acceptor's profile is
decryptable for the initiator too — without any other shared space and
without the inbox. The name itself appears once the SDK's background
identityRepo fetch lands, which needs the coordinator reachable. Until
then a side sees the peer id-only (`GET /v1/identities/:identity` with an
empty `name`), which clients must tolerate as they do for any contact. The
rows are SDK-internal: no read route serves them (§ Identities). The
exchange is 1-1 only; a regular space distributes the key through its
ACL.

**Discovery has no bespoke endpoint** — incoming requests are the space
list filtered on the status: `GET
/v1/spaces?status=one_to_one_pending` (pending and declined rows are
non-active, so they're hidden from the active-only default list, like
`deleted`), or `POST /v1/spaces/query[/subscribe]` over the `spaces`
dataset for a live view.

**Deletion is local-only.** A 1-1 is derived and not node-owned, so
`DELETE /v1/spaces/:spaceId` offloads it locally and propagates the
offload to the account's other devices, but never removes it from the
nodes — a later `POST /v1/spaces/one-to-one` re-derives and re-materializes
it from scratch.

#### Direct-add invites (added to a space by identity)

The counterpart of `POST /v1/spaces/:spaceId/acl/add`: when another
account adds this account to a regular space **by identity** (one ACL
record per batch — the SDK notifies every added account through the
coordinator inbox, durably retried), the space surfaces here as a
**synced** pending row. The account is already a full ACL member; like
the 1-1 gate, approval only governs whether the space is materialized —
nothing is downloaded until accepted. Authoritative SDK contract:
[`docs/15-direct-add-invites.md`](https://github.com/anyproto/any-sync-sdk/blob/main/docs/15-direct-add-invites.md).

```
POST /v1/spaces/:spaceId/invite/accept    → 200 SpaceInfo | 202 SpaceInfo
POST /v1/spaces/:spaceId/invite/decline   → 204
```

- **Incoming → pending.** The SDK's inbox notifier registers the row
  autonomously with `status:"invite_pending"` — synced account-wide
  (unlike the device-local 1-1 pending), carrying the sender-supplied
  name hint until the real metadata syncs after accept. Discover via
  `GET /v1/spaces?status=invite_pending` — no bespoke endpoint,
  mirroring the 1-1 pattern.
- **Accept** — `POST /v1/spaces/:spaceId/invite/accept`
  (`Service.AcceptInvite`). Flips the synced status to active (every
  device converges) and loads the space. `200` with the loaded
  `SpaceInfo` when content is pullable now; `202` when the accept is
  recorded but loading continues in the background (crash-safe — poll
  `GET /v1/spaces/:spaceId` for the flip). Idempotent; also overrides a
  prior decline. `404 space.not_found` for unknown ids,
  `409 space.not_invite_pending` when the row isn't awaiting approval,
  `409 space.not_a_member` when the ACL has removed the account since
  the add (the row turns `deleted`),
  `400 request.invalid_field` for 1-1 rows (use the one-to-one
  endpoints).
- **Decline** — `POST /v1/spaces/:spaceId/invite/decline`
  (`Service.DeclineInvite`). Writes a **synced sticky, non-terminal**
  marker (`status:"invite_declined"`) suppressing the invite on every
  device; a later accept overrides it. **No ACL change** — the account
  remains a member on the space's ACL. Returns 204.

#### Child spaces

An **organization** is a space under which spaces are created: it is
their **parent**, and they are its **children**. A child is a full
space with its own ACL, read key and members: membership in the parent
gives no access to it. The parent's owner and admins govern a child,
and read it only when they are members of it. Authoritative SDK contract:
[`docs/child-spaces.md`](https://github.com/anyproto/any-sync-sdk/blob/main/docs/child-spaces.md).

| | `type` and `spaceType` | Created by |
|---|---|---|
| Organization | `any.organization` | `POST /v1/spaces` with `spaceType: "any.organization"` |
| Child | `any.organization.space` | `POST /v1/spaces` with `parentSpaceId` |

The type is in the immutable space header: a space is created as an
organization, and a space of another type never becomes one. Read it
from `type`, not from `spaceType`: a derived space carries there a
free-text tag its application chooses. An organization is otherwise a
space like `any.space`: objects, chats, files, members and invites work
the same. Two things differ: it has children, and neither it nor a
child has a guest role (**No guest role**, below).

The operator of a network switches organizations on with a
child-spaces limit above zero (`childSpaces.limit` on
`GET /v1/account/limits`), and only once its nodes do not accept
protocol 13, the protocol a release that does not know the two types
speaks. A device on such a release then syncs nothing through the
network's nodes. The limit gates the children: the network accepts an
organization itself whatever the limit.

Devices of one account also sync directly, over the local network or
p2p, whatever the nodes accept. A device on such a release that gets
the rows that way, or got them while the nodes still accepted it, lists
and opens an organization and its children as ordinary spaces and
creates neither. It keeps neither `parentSpaceId` nor `refusal` of the
rows it receives, and an update of that device alone does not bring
them back: `parentSpaceId` returns when the space is next opened on an
updated device, and `refusal` at the coordinator's next answer about
that child, which a push from a device that holds it gets. It can also
delete an organization with no answer from the coordinator
(**Deleting**, below). So every device of an account runs a release
that knows organizations before the account uses them.

| Action | Who |
|--------|-----|
| Create a child | a writer, an admin or the owner of the parent |
| Read or write a child's data | the members of the child |
| Add a member to a child | the child's admins and owner, an admin below the `admin` role; only members of the parent can be added |
| List a parent's children | the parent's admins and owner |
| Remove a member of a child | the child's admins and owner; the parent's admins and owner, without the child's read key |
| Change a child's owner | the child's owner; the parent's owner |
| Delete a child | the child's owner; the parent's owner |
| Delete a parent | the parent's owner, once it has no children |

Only an organization has children. A space of type `any.space`, the
tech space, a one-to-one space, a derived space and a child have none:
nesting has one level. The number of child spaces is a limit of the
account that owns the parent, counted across all the organizations it
owns, whoever creates the children (`childSpaces` on that account's
`GET /v1/account/limits`). A child's files and its member limits are
charged to the owner of the child, as for any space; only the number of
children is charged to the owner of the organization.

**Creating a child.** `POST /v1/spaces` with `parentSpaceId`
(`Service.CreateChild`) creates the space under that organization and
returns its `201 SpaceInfo`. Like any create it is local and needs no
network. The caller owns the child, and nothing is written to the
parent.

```json
// POST /v1/spaces
{ "name": "Acme", "spaceType": "any.organization" }
// → 201
{ "id": "bafyrei…", "name": "Acme", "status": "active", "ownRole": "owner",
  "type": "any.organization", "spaceType": "any.organization", … }

// POST /v1/spaces
{ "name": "Design", "parentSpaceId": "bafyrei…" }
// → 201
{ "id": "bafyrei…", "parentSpaceId": "bafyrei…", "name": "Design",
  "status": "active", "ownRole": "owner",
  "type": "any.organization.space", "spaceType": "any.organization.space", … }
```

Only this form creates a child: `spaceType` beside `parentSpaceId` is
`any.organization.space` or empty, and that type with no `parentSpaceId`
is `400 request.invalid_field`. `anySpaceType` beside `parentSpaceId`
says what the account uses the child for, as on any space (§ Spaces): a
request that names none leaves the child without one, whatever its
organization carries. A use the account's derived space serves is
`409 space.derived_exists` for a child too, while the device holds that
space.

The parent is an organization of the account's own list. The call
refuses what that list already shows, and names the parent in
`details.parentSpaceId`:

| Parent | Error |
|--------|-------|
| not a space id | `400 request.invalid_field` (`details.field: "parentSpaceId"`) |
| not in the account's list | `404 space.not_found` |
| deleted | `409 space.deleted` |
| a join or an invite not accepted yet | `409 space.not_accepted` |
| not an organization: a space of type `any.space` or of any other type, a child, a derived space, a one-to-one space, the tech space | `409 space.parent_invalid` |
| the parent's live ACL (when loaded) or row shows the account's role below writer: `reader` | `403 space.parent_permission_denied` |

Nothing is created on any of them.

A parent whose row has no type yet is not judged here: the coordinator
refuses a child of a space that is not an organization when the child
is first pushed (`refusal: "parent_invalid"`).

An unloaded parent whose row has no role yet is not judged either:
`ownRole` reads `none` until this device has loaded the parent, and
stays `none` on a device that does not store it (when the parent is
loaded on this device, its live ACL role is consulted directly). The
coordinator checks the role when the child
is first pushed: the account must then be a writer, an admin or the
owner of the parent, and the parent's owner below its child-spaces
limit. Offer the action when the parent's `SpaceInfo.ownRole` is
`writer`, `admin` or `owner`. A child of a parent the account owns, or
of one this device does not store, is pushed once a node holds the
parent: at once when one holds it already.

**The parent link.** `SpaceInfo.parentSpaceId` is the parent of a child
space, as the signed space header names it. It never changes. It is
omitted on a top-level space, and on a joined child until this device
first loads it. A member finds the children it belongs to in the space
list, by this field.

**A refused child.** The network accepts a child when it is first
pushed, and the coordinator can refuse it. A refused child stays a
usable local space: `status` is `active`, reads and writes work, and no
node holds it. `SpaceInfo.refusal` names the failed check:

| `refusal` | Cause | What ends it |
|-----------|-------|--------------|
| `parent_not_available` | the parent is not on the network yet: the coordinator does not know it, or cannot read its ACL | the parent reaching the network; nothing, for a parent that was deleted before it reached the network |
| `parent_deleted` | the parent is deleted, or its deletion is under way | nothing by itself; `retry-push`, once the owner of the parent has taken its deletion back |
| `parent_invalid` | the parent is not an organization | nothing |
| `parent_permission_denied` | the account is below writer in the parent | a role of writer or above in the parent |
| `child_limit_reached` | the parent's owner is at its child-spaces limit | a higher limit of that account, or fewer children |
| `space_limit_reached` | the account that created the child is at the network's limit of spaces for one account | fewer spaces of that account, or a higher limit |

`child_limit_reached` is a limit of the parent's owner, and
`space_limit_reached` one of the child's own creator: the coordinator
counts the spaces of that account on the network, whatever their type.
No route reads that number.

One more value is set on a deleted space, not on a child:
`has_children`, the deletion on the network waits for the space's
children. `refusal` is omitted when nothing is refused; on the raw
space-list rows it is absent or `"none"`.

The refusal is synced: every device of the account reads it, also one
that holds no copy of the child. It clears when the coordinator accepts
the space for any device that holds it. Each such device asks again by
itself — a minute after a refusal, then after two, four and so on, up
to once an hour, and once after a restart — except after
`parent_invalid`, which no retry changes, and after `parent_deleted`,
which only `retry-push` asks about. A deleted child keeps no refusal:
the server clears it on a row that reads `deleted`, with no network.

The two refusals for the parent call for different things.
`parent_not_available` passes when the parent reaches the network: wait,
or ask at once with `retry-push`. `parent_deleted` does not pass by
itself: remove the child with `DELETE /v1/spaces/:spaceId`, keep it as
a local space, or call `retry-push` once the owner of the parent has
taken the deletion back. The coordinator gives this answer also while
the deletion of the parent is pending, where the deletion of its
owner's account holds it until that account is deleted or the request
is reverted (§ Account → Deletion): a child refused meanwhile stays
refused after the revert until `retry-push`. A parent that was deleted
before it ever reached the network is one the coordinator does not
know: its child keeps `parent_not_available` until it is removed.

`POST /v1/spaces/:spaceId/retry-push` (`Service.RetryPush`) asks the
coordinator at once, for a child whose cause is gone. No body. The
coordinator's answer is on the row before the reply:

| Reply | Meaning |
|-------|---------|
| `204` | Accepted. `refusal` is cleared and the space is pushed to the nodes in the background. |
| `409 space.parent_not_available`, `409 space.parent_deleted`, `409 space.parent_invalid`, `403 space.parent_permission_denied`, `409 space.child_limit_reached` | Refused again. `refusal` names that check. |
| `409 acl.limit_reached` | Refused again for the account's limit of spaces: `refusal` reads `space_limit_reached`. The code is the one of the plan limits (§ ACL operations); the message names this limit. |
| `409 account.plan_required` | A sync plan is required to write to the network; `refusal` is unchanged. |
| `409 account.deletion_pending`, `409 account.deleted` | The coordinator accepts no space of the account (§ Account → Deletion), and `refusal` is unchanged. `account.deletion_pending` when the deletion state this device keeps (`GET /v1/account`) reads pending: revert the deletion, then call again. `account.deleted` otherwise: the account is deleted, or the device has not read a pending deletion yet, which it does every five minutes. |
| `409 space.parent_not_available` with `refusal` unchanged | The parent is the account's own, or one this device does not store, and no node holds it yet: the call asked the nodes for it, and they answered that they do not hold it. The coordinator was not asked; the server asks when one does. |
| `503 network.unreachable` | The coordinator could not be reached, or a node was out of reach or gave no answer about such a parent: a node that does not answer in its time, a request that is dropped. Nothing changed. A call whose own request ends first is `503 server.unavailable`. |
| `409 space.not_child` | The account's list shows the space has no parent. |
| `409 space.not_stored` | This device has no copy of the space. A device that holds it retries the push. |
| `404 space.not_found`, `409 space.deleted`, `409 space.not_accepted` | The account does not hold the space as an accepted one. |
| `400 request.invalid_field` | `spaceId` is not a space id (`details.field: "spaceId"`). |

A refused child is shared with nobody: no node holds it. On it
`POST …/invites` and `POST …/acl/add` answer at once with the code of
the recorded refusal, the one `retry-push` answers, on every device of
the account (the refusal is on the synced row; a device that does not
store the child asks the nodes for it first, and with no node in reach
it answers only when the request ends; on a device that stores the
child, without a write plan the owner's call returns
`409 account.plan_required` first, before shareability and refusal
checks):
`409 space.parent_not_available`, `409 space.parent_deleted`,
`409 space.parent_invalid`, `403 space.parent_permission_denied`,
`409 space.child_limit_reached`, or `409 acl.limit_reached` for
`space_limit_reached`.
`GET …/children` on it answers the same code, and so do the guest key
routes (`POST` and `DELETE …/guest-key`) on a device that does not
store the child. On a device that stores it, those routes and an add at
`guest` answer `409 acl.no_guest_role` instead: that refusal comes
first there.

A refused child that is no longer wanted is removed with
`DELETE /v1/spaces/:spaceId`.

**Listing the children of a parent.** `GET /v1/spaces/:spaceId/children`
(`Service.Children`) answers an admin or the owner of the parent with
every child, the ones the account is no member of included:

```json
// GET /v1/spaces/:parentId/children
{ "children": [
  { "id": "bafyrei…", "status": "active" },
  { "id": "bafyrei…", "status": "deletion_pending" }
] }
```

`status` is the child's state on the network: `active`, or
`deletion_pending` when its deletion was requested and is not finished.
A deleted child is listed as `deletion_pending` until the coordinator
has finished deleting it, and not at all after that. The coordinator
answers on every call and
nothing is stored: no row is created for a listed child, and the call
needs the network (`503 network.unreachable`). Any other caller is
`403 space.parent_permission_denied`; an id that is not a space id is
`400 request.invalid_field`. A space the coordinator does not know is
`404 space.not_found`, unless the account holds it as an active space;
one the coordinator holds as deleted or in deletion is
`409 space.deleted`. A member below admin finds the children it belongs
to in the space list, by `parentSpaceId`.

The type of the space is not checked. An admin or the owner of a space
that is not an organization (a space of type `any.space`, a child, a
derived space) gets `200 {"children": []}`, and any other member
`403 space.parent_permission_denied`: an empty list does not say the
space can have children, `type` in its `SpaceInfo` does.

A parent the account has just created is not on the network at once.
Until it is pushed the list answers `409 space.not_pushed`, and then
`409 space.parent_not_available` until the ACL of the parent has reached
the network as well. Both pass by themselves, and neither says the
parent is gone: it stays in the space list. `409 space.not_pushed` is
only for a space whose row holds no `refusal`: a refused child stays on
no node until its refusal clears, and the list answers the code of that
refusal for it.

**Governing a child from the parent.** The routes under
`/v1/children/:childId` reach a child from outside it. They take the
child's id alone: the coordinator reads the parent from the child's
header. The caller need not be a member of the child, and the child is
not added to the space list, loaded or synced. Each needs the network.

```
GET    /v1/children/:childId/members                                    → 200 {members: [{identity, permission, status}], rotationPending}
POST   /v1/children/:childId/acl/remove      { identities }             → 204
POST   /v1/children/:childId/acl/ownership   { newOwner, oldOwnerPerm } → 204
DELETE /v1/children/:childId                                            → 204
```

| Route | The network accepts it from | Effect in the child |
|-------|-----------------------------|---------------------|
| `GET …/members` | any account: it is the read of the parent's admins and owner, and the nodes serve the ACL of a space to whoever asks | None. Lists the accounts of the child with role and status, and says whether a key rotation is pending. |
| `POST …/acl/remove` | an admin or the owner of the parent, and nobody else: no role in the child allows it | The members lose their permissions at once. The read key is not changed. The child's owner cannot be removed, and an admin of the parent does not remove an account that is an admin or the owner of the parent. |
| `POST …/acl/ownership` | the owner of the parent; the child's own owner | `newOwner`, an active member of the child and a member of the parent, becomes its owner. The previous owner stays a member with `oldOwnerPerm` (`reader`, `writer` or `admin`); removing them is a separate call. |
| `DELETE` | the owner of the parent; the child's own owner | The child is deleted on the network, for all its members. |

The child's own owner is accepted on the last two whatever its role in
the parent, as the owner of any space changes its owner and deletes it.

`GET …/members` is how the parent side learns who is in a child: the
identities to remove, and the active members one of whom can become the
owner. It reads the child's ACL off the nodes once: the accounts and
`rotationPending` come from that one read. An ACL names accounts by
identity, so a row is `{identity, permission, status}` with no `name`
or `iconCid`: those are not readable without the child's keys. Resolve
a name from the parent's own roster (`GET /v1/spaces/:parentId/members`)
or the identities directory.

An account added with `POST …/acl/add` is an `active` member in the ACL
at once, whether it accepts the invite or declines it:
`POST …/invite/decline` changes no ACL. `GET …/members` does not tell
the two apart, and `POST …/acl/ownership` hands the child to either; an
owner that has not accepted holds the child on no device until
`POST /v1/spaces/:spaceId/invite/accept`.

The bodies are those of `POST /v1/spaces/:spaceId/acl/remove` and
`…/acl/ownership`. Those two stay the calls of a member of the child
with the role for it: an admin or the owner of the child removes
members there, which changes the read key in the same record.

`DELETE /v1/children/:childId` and `DELETE /v1/spaces/:spaceId` are
different calls. The second is for a space of the account's own list:
on a child it deletes on the network only for the child's owner, and
for any other member, the parent's owner included, it removes the child
from the account alone. The first deletes the child for everyone, for
the parent's owner and for the child's own owner, and the coordinator
answers before the reply. When the account also holds
the child in its list, the row then reads `deleted` and the local copy
is removed.

| Error | Meaning |
|-------|---------|
| `503 network.unreachable` | No node or coordinator could be reached. Nothing changed. |
| `409 account.plan_required` | A sync plan is required to write to the network (`acl/remove`, `acl/ownership`). |
| `403 space.parent_permission_denied` | The network does not accept the call from this account (the table above), or an admin of the parent removes an account that is an admin or the owner of the parent. |
| `409 acl.not_parent_member` | The new owner is no member of the parent. |
| `404 members.not_found` | An identity is no member of the child: one of the removed, or the new owner. |
| `403 acl.forbidden` | The child's ACL forbids the record: the child's owner or the caller among the removed identities; a new owner who is the owner already. |
| `409 space.not_child` | The space has no parent. The account's list shows it for a space the account holds, and nothing is sent. `DELETE` also answers it for an active top-level space of another account, an organization included, which the coordinator shows. |
| `409 space.parent_not_available` | The coordinator cannot read the ACL of the child's parent, and the parent is not deleted: its ACL can reach the network later (`acl/remove`, `acl/ownership`, `DELETE`). |
| `409 space.parent_deleted` | The parent of the child is deleted, or its deletion is under way (`acl/remove`, `acl/ownership`, `DELETE`). |
| `404 space.not_found` | The coordinator does not know the space. |
| `409 space.deleted` | The coordinator holds the space as deleted or in deletion. `DELETE` of such a child is done and answers `204`. |
| `400 request.invalid_field` | `childId` is not a space id (`details.field: "childId"`), an identity is malformed or listed more than once (`details.field: "identities"`), or `oldOwnerPerm` is `none`, `guest` or `owner`. |
| `400 request.missing_field`, `400 request.schema` | An empty `identities`, a missing `newOwner` or `oldOwnerPerm`; an unknown permission string. |

`acl/remove` and `acl/ownership` fail when the child's ACL changes
while they run, and are safe to repeat.

A top-level space of another account, an organization included, has no
parent to refuse the caller for. On it `acl/remove` and `acl/ownership`
answer `403 acl.forbidden`, or `404 members.not_found` for an identity
that is no account of that space, and not
`space.parent_permission_denied`; `GET …/members` lists its accounts.
That read answers for any space the account does not hold, so whoever
knows the id of a space reads the identities and roles of its accounts,
and no names.

**Rotation pending.** `POST /v1/children/:childId/acl/remove` removes
without the child's read key, so the removed members keep the current
key: they are members no longer, and read what is written until the key
changes. `GET /v1/spaces/:spaceId/members` of the child reports it as
`rotationPending: true`, to the members of the child.
`GET /v1/children/:childId/members` reports the same state to the
parent side (`Service.ChildMembers`), from its read of the ACL the
nodes serve: `true` from the removal until the child's key is changed.

No call ends it. A device writes the key change by itself when its
account is an admin or the owner of the child and the device holds the
child with its read key:

- when the server starts, for every child the device holds;
- while it runs, when the removal reaches a child that is loaded: one
  loaded at start, or opened by a request since;
- with the network reachable: a change that could not be published is
  retried for as long as the rotation is pending;
- once: when two devices write it at the same time, the network takes
  one record.

A device holds a child once it has loaded it: the device that created
it or accepted the invite or the join, and any other device of the
account after the first request that opens the space there
(`GET /v1/spaces` opens every active space). A device that has only the
row of the child does not rotate.

`rotationPending` reads `false` on a device once the change is applied
there; the same change gives the space row a new `push.encKeyId`, which
the space-list stream delivers.

When no key-holder is left in a child, the rotation cannot happen: the
child has no device of an admin or the owner that holds it,
`rotationPending` stays `true`, and deleting the child with
`DELETE /v1/children/:childId` is the only lever.

After a removal the network checks a change against the ACL record the
change names. A change of the removed member that names a record from
before the removal is valid, and the other members read it, as in any
space. The server names the head of its own copy of the ACL in a
change, so the removed member's device stops writing once that copy
shows the removal.

**Members of a child.** Only an account that is a member of the parent
becomes a member of a child, or the owner of a child. The coordinator
checks every way in, and its refusal is `409 acl.not_parent_member`:

| Call | Refused when |
|------|--------------|
| `POST …/acl/add` | one of the added accounts is not a member of the parent; nobody of the batch is added |
| `POST …/acl/accept` | the joiner is not a member of the parent any more: it left the parent after it asked |
| `POST /v1/spaces/join` | this account is not a member of the parent; no row is written |
| `POST …/acl/ownership` | the new owner is not a member of the parent, whoever hands the child over |

The same calls answer `409 space.parent_not_available` while the ACL
of the parent is not on the network yet, which passes by itself, and
`409 space.parent_deleted` when that parent is deleted or its deletion
is under way.

Every other members, invite and ACL route works on a child as on any
space, on the caller's role in the child.

**No guest role.** An organization and its children have no guest role:
no account is a guest in one, and none has a guest key. A read-only
member is a `reader`. In both types these calls answer
`409 acl.no_guest_role`:

| Call | Refused |
|------|---------|
| `POST …/guest-key`, `DELETE …/guest-key` | always |
| `POST …/acl/add` | when an account is added with `guest`; nobody of the batch is added |
| `POST …/acl/permissions` | when a change is to `guest`; no change of the batch is made |
| `POST …/acl/accept` | with `permission: "guest"` |

The type of the space decides (`SpaceInfo.type`), for any caller and
before its role is checked, and nothing is sent. A refused child
answers so on a device that stores it (**A refused child**, above). A
space of type `any.space` keeps its guest key and its guests. The
coordinator enforces the same rule: it refuses an ACL record that makes
an account a guest in the two types.

**Deleting.** `DELETE /v1/spaces/:spaceId` on a child deletes it on the
network only for its owner; for any other member, the parent's owner
included, it removes the child from the account alone.

A parent is deleted after its children, and a deleted child is one
until the coordinator has finished deleting it. So delete the children,
delete the parent once `GET /v1/spaces/:spaceId/children` lists none,
and remove each child that delete names:

```
GET    /v1/spaces/:parentId/children     → the children; DELETE /v1/children/:childId each active one
GET    /v1/spaces/:parentId/children     → later: {"children": []}
DELETE /v1/spaces/:parentId              → 204
                                         → 409 space.has_children with details.childSpaceId:
                                           DELETE /v1/spaces/:childSpaceId, then the parent again
```

While the list still holds a child, one in deletion included, the
delete of the parent answers `409 space.has_children` with nothing
changed (§ Spaces, above), and is made again later.

The list is the coordinator's: a child that no node holds, one the
coordinator refused or one not pushed yet, is not in it. It is in the
account's own space list, and blocks the delete of the parent as well:
`409 space.has_children` then carries its id in `details.childSpaceId`.
`DELETE /v1/spaces/:spaceId` removes such a child, and the parent's
delete is made again; it names the next one, if there is one. The same
refusal with no `details.childSpaceId` is the coordinator's, for a
child that is left on the network.

The delete of a parent the account owns, or whose owner this device
does not know, needs the coordinator's answer: without one it is
`503 network.unreachable`. Nothing is written on this device, and the
deletion can be pending on the network: repeat the call, and read the
next answer as § Spaces, above, says.

A refused delete changes nothing on the network: the parent stays an
active space there. Only an account that is a writer or above in the
parent and holds it as an active space creates children under it, and
each new child is one more the delete waits for.

An organization can be deleted with no answer from the coordinator
about its children, in three ways: by a device on a release that does
not know the two types, which deletes it like any space; on this
release for a row with no type and no role, which is deleted with no
answer (the delete takes an answer of the coordinator for a row with no
`type` yet that shows the account as the owner and names no parent);
and while a deletion of the account itself is pending (§ Account →
Deletion), when the coordinator holds the organization in deletion and
answers the delete with that, and the organization is active on the
network again once the account's deletion is taken back.
The row reads `deleted` at once and the network delete is sent later.
When the coordinator refuses it for children, the deleted row reads
`refusal: "has_children"`. `GET …/children` and
`DELETE /v1/children/:childId` work on such a parent. The server sends
the waiting delete again by itself, on every pass of its reconciler and
after each accepted child delete; it goes through once the last child
is finally deleted, and `refusal` clears.

The deletion of the account is refused the same way:
`POST /v1/account/deletion` answers `409 space.has_children`, with
nothing changed, while a space the account owns holds a child space of
another account. `GET …/children` of each organization the account owns
lists its children, and `GET /v1/children/:childId/members` names the
owner of one. The caller deletes the children of other accounts
(`DELETE /v1/children/:childId`), or hands their organizations to
another owner (`POST …/acl/ownership`), and asks again. The account's
own children are deleted with it.

#### Query / subscribe the space list

`GET /v1/spaces` (`Service.List`) is the mapped convenience — it
returns the public `SpaceInfo` shape (status / ownRole projected from
the raw tech-index rows). For a **filterable / sortable / live** view,
the generic windowed primitive reads the tech-space `spaces` dataset
directly:

```
POST /v1/spaces/query              snapshot   → { records, total?, hasNext? }
POST /v1/spaces/query/subscribe    SSE        → ready → snapshot → changes → closed
```

Both wrap `Service.Query(SpaceIndexObjectId(), "spaces")` and take the
same body as the per-object `…/query` endpoints (`filter` / `sort` /
`limit` / `offset` / `includeTotal` / `mailboxCapacity` /
`driftBudgetPercent` / `projection`), plus an optional `dataset`
override; there is no `objectId` — the target is the tech-space index
object. `dataset` is the closed allowlist `{spaces, profile}` (default
`spaces`) — anything else returns `400 request.invalid_field`. The
tech-space index object also hosts the `identities` directory, whose
rows carry a synced decryption key; it is **not** reachable here — read
it through `GET /v1/identities`. Records are the **raw** tech-index rows
(not the mapped `SpaceInfo`). The guest and invite private-key fields
of `spaces` rows (`guestKey`, `issuedGuestKey`, `issuedInviteKeys`) are
withheld, and a filter, sort or projection naming one is
`400 request.invalid_field`. Rows carry `createdAt` as an instant —
`{"$date": "<RFC 3339>"}`, absent on unstamped rows — so newest-first
creation ordering is `{"sort": ["-createdAt", "-id"]}` and a range filter
takes the same shape (`{"$gte": {"$date": "…"}}`). The mapped
`SpaceInfo.createdAt` on `GET /v1/spaces` is a plain RFC 3339 string.
The subscribe frame set and `closed` reasons are identical to the
per-object `…/query/subscribe` (§ Subscribe (Server-Sent Events),
`docs/04-events.md`); a space joined on another device or head-synced
in arrives as an `added` change.

#### Dataset schema discovery

```
GET /v1/spaces/:spaceId/datasets   → { datasets: [ { name, schema, owners?, module?, shared?, indexes? } ] }   Space.Datasets
GET /v1/datasets                   → { datasets: [ { name, schema } ] }                     Service.Datasets
```

`schema` is a standard **JSON Schema** object per dataset
(`{type:"object", properties:{…}, additionalProperties:<dynamic>}`).
`name` is the storage collection — what `dataset` names on every read
and write. `module` is the serving module (`records` for schema-enforced
runtime datasets, `chat` / `editor` for the compiled-in ones); it is
absent on built-in datasets (`objects`, the SDK's system datasets) and
on a registered type's statically declared datasets. `owners` lists the
types whose parts declare the storage collection: the one declaring
type of a namespaced `<typeId>_<key>` instance, every type declaring a
module's canonical one (`editor_blocks`, `chat_messages`). A storage collection lives on an object only while
the object's type is one of its owners (a type definition object counts
as its own), so consumers gate indexing/eviction on that set; a
canonical one nothing declares yet is listed without `owners`, and no
object can hold it until a type declares the module (§ Parts and
modules). `shared: true` marks a shared dataset (§ Shared datasets),
and `indexes` lists its valid declared indexes
(`[{key, fields, sparse?}]`, § Declared indexes). Each property carries
an `x-scope` extension keyword classifying the field:

- `synced` — user/DAG-written, synced to everyone in the space;
- `derived` — handler-computed, read-only to writers (e.g. chat
  `creator` / `createdAt`);
- `local` — device-local, never synced (e.g. chat `unread` /
  `unreadMention` / `unreadReactions` — written via the local-scope
  `POST …/modify` route, § Modify records);
- `account` — synced across this account's devices only, invisible to
  other members (property definitions only; a dataset record field
  cannot be written at account scope).

Every field the server declares also carries `description`, and
`x-format` where the descriptor vocabulary (docs/27-descriptors.md)
names its value — `chat_messages.createdAt` is `{"type": "datetime"}`,
`unread` is `{"type": "checkbox"}`, the `objects` row's derived
`createdAt` is `{"type": "datetime"}` (the synced `any.*` values are not
row-root fields; their slice is on `GET …/types/any/properties`). A
field with no slug (the markdown `text` bodies, identities,
record ids, opaque objects) describes itself in `description` alone.

`additionalProperties:true` marks a dynamic dataset (free-form keys
allowed, defaulting to synced — e.g. the per-owner `objects` namespaces
and the chat/editor storage collections, which declare their known
fields while staying open). The per-space form lists every storage
collection the space hosts (`objects`, the module canonicals
`chat_messages` / `editor_blocks`, every namespaced instance and
runtime definition the space's types declare); the account-wide form lists the tech-space
system datasets (`spaces`, `profile`, `devices`, `identities`, …) — of
those, only `spaces` and `profile` are readable through the space-list
query/subscribe above.

Datasets with behavioral schema declarations (§ Runtime dataset schemas)
carry further extension keywords in the document:

- per-field `x-mutable-by` (`author` / `any`; absent = write-once) and
  `x-stamp` (`creator` / `createTime` / `modifyTime` — derived at apply
  time, client writes rejected);
- doc-level standard `required` (fields that must be present on
  create), `x-delete-by` (`author` / `none`; absent = anyone may delete),
  `x-id` (`user`, with `x-id-pattern` / `x-id-max-length`; absent =
  auto-derived record ids), and `x-search` (`{title, text, scope}` —
  the record fields the search indexer extracts and the index scope
  the entries land under, `docs/13-index.md` § The schema chunker).

#### Update space metadata

`PATCH /v1/spaces/:spaceId`

```json
{ "name":        "Project Phoenix",
  "description": "shared notes + chat",
  "iconCid":     "bafy..." }
// → 204
```

All three fields are optional but at least one must be present —
an all-empty body returns `400 request.missing_field`. A member
without write permission gets `403 space.read_only`; so does a removed one
until its row turns `deleted`, then `409 space.deleted`. Field semantics
mirror the SDK's pointer-to-string contract: a key absent from the JSON
body leaves the field unchanged; a key present with an empty string
clears the field. `spaceType` is intentionally not patchable; it's
pinned by the initial Create.

The write lands on the in-space `spaceIndex` object's `objects` row
(`spaceIndex.name` / `.description` / `.icon`) and CRDT-replicates to
every member. Each peer's indexer hook
mirrors the converged state into its own local tech-space row.
Because the mirror runs asynchronously (subscription delivery, not
in-line with the local write), an immediate follow-up `GET
/v1/spaces/:id` may briefly return the pre-patch values. Callers that
need the converged state poll, or attach a `…/objects/query/subscribe`
stream filtered on `spaceIndexObjectId`.

#### Per-space settings (account-private)

`PATCH /v1/spaces/:spaceId/settings` → `Spaces().SetSettings`

```json
{ "set":   { "notifyMode": "mentions" },
  "unset": [ "someOldKey" ] }
// → 204
```

A per-key patch of the `settings` object on the space's **tech-space
row** — separate from `PATCH /v1/spaces/:spaceId`, which writes the
*member-replicated* spaceIndex (name / description / icon).

- **Account-private by construction**: the tech space is per-account
  (owner-only ACL), so settings sync across the account's own devices
  and are invisible to other space members.
- **Keys** are the caller's vocabulary — non-empty, single-level (no
  dots; `400 request.invalid_field`). `anySpaceType` is not a setting
  and is refused the same way. Push reads `notifyMode`
  (`all | mentions | none`, `docs/20-push.md`); other client settings
  live alongside.
- **Values** are scalars only: string, number, or bool
  (`400 request.invalid_field`).
- At least one `set` or `unset` entry is required
  (`400 request.missing_field`); a key may not appear in both
  (`400 request.invalid_field`).
- Works on **any row the account knows** — deleted tombstones and
  pending 1-1s included (mute a pending 1-1 before accepting). Unknown
  ids return `404 space.not_found`.

Reads are passthrough — no bespoke read endpoint: `SpaceInfo.settings`
on `GET /v1/spaces[/:id]`, or the raw rows from
`POST /v1/spaces/query[/subscribe]` for live cross-device updates.
The raw rows' `settings` also hold `anySpaceType`.

#### Force a head-sync round (sync now)

`POST /v1/spaces/:spaceId/sync`

```
// → 204 (no body)
```

Wraps `Space.SyncHeads`: forces an immediate head-sync (diff) round
against the space's responsible nodes instead of waiting for the
periodic headsync timer. The call **blocks** until the round completes,
then returns `204`. Periodic and reactive sync keep a space current on
their own; this is for on-demand convergence (a "sync now" button,
tests). A single round exchanges heads with the node; for a
writer→reader handoff, sync the writer first (push to the node) then
the reader (pull back). For a plan-gated space (where sync-write grants
currently disallow pushing), the round is pull-only against hosted sync
nodes (direct LAN/P2P peers still sync both ways) and the call also
triggers an asynchronous sync-receipt refresh (debounced to at most
once per minute).

#### POST /v1/spaces/:spaceId/search — local search index

A consumer-side endpoint with no SDK method behind it: it queries the
server's local search index (FTS + vector over the chunker feed —
contract, scopes, and indexing pipeline in `docs/13-index.md`).
Requires `index.enabled` (default true); `409 index.disabled`
otherwise.

Body:

```json
{
  "query":   "zeppelin disaster",     // required; supports "phrases", prefix*, "phrase pre"* and ^anchors on the FTS leg
  "scopes":  ["chat", "basic"],       // optional scope slugs (open set — see docs/13-index.md); empty = all
  "limit":   10,                      // optional: max records (default 10; above 100 clamps to 100); title hits count
  "mode":    "hybrid",                // optional: hybrid (default) | fts | vector | title
  "require": ["1937"],                // optional must-have terms (phrase/prefix ok); enforced in every mode
  "exclude": ["fiction"],             // optional must-not terms
  "maxData": 512,                     // optional: runes of `data` per hit around the first match (default 512; -1 = whole chunk)
  "passages": 3,                      // optional: further matching chunks per record on hit.passages (default 0, max 10)
  "filter": {"any.collections": {"$nin": ["bin", "template"]}}  // optional: keep hits whose HOST OBJECT row matches (the /objects/query filter grammar); every mode
}
```

User property values index by default under the dedicated scope
`props` (self-describing `"<prop name>: <value>"` entries; opt-out per
property via `meta.index: "none"`). Props docs are FTS-only — they
surface through the FTS leg (hybrid included) but never through
vector. A content-only search passes `scopes` without `props`.

Reply:

```json
{
  "hits": [
    { "scope": "basic", "objectId": "…", "dataset": "prop",
      "recordId": "name", "data": "Zeppelin disasters of 1937",
      "dataTotal": 26, "score": 4.21, "match": "prefix" },
    { "scope": "chat", "objectId": "…", "dataset": "chat_messages",
      "recordId": "…", "data": "the zeppelin disaster of 1937",
      "dataTotal": 29, "score": 0.92 },
    { "scope": "email", "objectId": "…", "dataset": "email_messages",
      "recordId": "…", "chunk": 2, "data": "…the Hindenburg burned at…",
      "dataOffset": 1210, "dataTotal": 1984, "score": 0.47 }
  ],
  "mode": "hybrid",
  "vectorStatus": "used",
  "scoreScale": "unit"
}
```

**Title matches lead the reply.** In `hybrid` and `fts` the first hits
are the objects whose NAME matches the typed words — the title pass,
`docs/13-index.md` § Search — one hit per object, shaped as the name
doc (`dataset: "prop"`, `recordId: "name"`, `data` the name) and marked
with `match`: `exact` (the name is the typed words), `prefix` (it starts
with them), `phrase` (they appear in order inside it) or `words` (every
word present, any order); in that order, the shortest names first
within a tier, ties alphabetical. The last typed word is completed —
`ka` matches Kart — unless `query` ends in whitespace; typed `"`, `*`
and `^` are text here. Title hits count toward `limit`; the content
legs fill the rest, and when the titles fill the page no content leg
runs and the query is not embedded (`vectorStatus: "skipped"`,
`"disabled"` on a server without an embedder, where `mode` reads `fts`).
A content hit has no `match`, and a title-listed object's other records
still appear as content hits. `mode: "title"` runs the pass alone — the
per-keystroke call for a search box — and takes no `scopes` and no
`passages` (`400 request.invalid_field`). `require` / `exclude` bind a
title hit against the name alone: a term that occurs only in a body
keeps the object out of the title block, and the body still answers
through the content legs; `filter` binds a title hit like any other.
The pass runs only when `scopes` is empty or includes `basic`. Title
and content scores are different scales: the order is authoritative.

**One hit per record; `limit` counts records.** Long records are
indexed as several chunks (~2000 runes each, `docs/13-index.md`
§ Chunking long records); the hit shows the record's best-ranked chunk
— `chunk` (omitted when 0) says which — and `limit` distinct
`(objectId, dataset, recordId)` come back whenever the index holds
that many matches, however many chunks one record contributes. The
other matching chunks of a record are available on request:
`passages: N` (max 10, `400 request.invalid_field` above) adds up to N
further chunks per hit as `passages: [{chunk, data, dataOffset,
dataTotal, score}]`, best first — the chunks that ranked within the
search window, not every chunk of the record. Each leg reads until its
window covers enough records (at most 1000 chunks deep), so the reply
can still hold fewer than `limit` records when one record dominates
that whole window (`docs/13-index.md` § Search).

**`data` is a bounded window, not the record.** Within a hit (and each
passage), `data` is at most `maxData` runes (default 512) cut around
the first query / `require` term, the head when nothing matches
literally; `dataOffset` (omitted when 0) is the window's rune offset
into the chunk's indexed text and `dataTotal` that text's rune length
— `data` is the whole chunk iff `dataOffset` is 0 and its rune length
equals `dataTotal`. `maxData: -1` returns the whole chunk; `maxData <
-1` is `400 request.invalid_field`. A reply is bounded by `limit ×
(1 + passages) × maxData` runes of text (chunk size, ~2000 runes, in
place of `maxData` when it is -1). The full record is one
dataset query away (`docs/08-clients.md` § 6).

**`filter` binds every hit to its host object.** The condition is the
`/objects/query` filter grammar verbatim — `any.type`, `any.collections`,
`<ownerId>.<propId>`, `modifiedAt`, `id`, `$and` / `$or` / `$nin` … — and
a hit is kept only if its object's `objects` row matches, in every mode;
`limit` still counts matching records. The row is read live, so a
property write (a bin move: `{"any.collections": {"$nin": ["bin"]}}`) is
honored by the next search with no re-index. Record fields of the hit's
own dataset (a message's `creator`, a block's `type`) are not
filterable. `null` and `{}` mean no filter; a bad one is the query endpoints'
own `400 filter.invalid` / `filter.unknown_operator`. The reply carries
`truncated: true` (absent otherwise) when the server's read budget
under the filter ended before `limit` matching records were found — a
narrow filter over a query that matches most of the index; the page may
be shorter than the index could fill. How the server chooses between
restricting the legs and post-filtering them, and the budgets:
`docs/13-index.md` § Filtering by object.

`require` / `exclude` are a contract on every returned hit, whatever
the mode: the FTS leg matches on them, and vector hits (hybrid and pure
`vector`) are post-filtered against the FTS index before fusion, so
fusion can never re-admit a hit the lexical leg would have refused.
Terms are matched by the index analyzer — a `"phrase"`, `prefix*`,
`"phrase pre"*` or `^anchored` term behaves as it does in `query`.

`mode` in the reply is the mode that actually ran: `hybrid` degrades to
`fts` when no embedder is configured, it is unreachable, or the query
embedding does not finish within the server's budget
(`index.search.queryEmbedTimeout`, default 5 s); `mode:
"vector"` requests get `400 index.no_embedder` (none configured) or
`503 index.embedder_unavailable` (configured but down or too slow —
retryable — or answering at another dimension than the index, until it
is rebuilt).

`vectorStatus` tells the consumer — typically an agent deciding how
much to trust recall — whether semantic search took part, and why not:

| Value | Meaning |
|-------|---------|
| `used` | the vector leg ran and took part in the ranking |
| `unavailable` | embedder configured but unreachable or over budget for this query — results are lexical-only; retrying later may differ — or its model answers at another dimension than the index, until the index is rebuilt |
| `disabled` | no embedder configured on this server — vector can never run until config changes |
| `skipped` | the caller asked for `mode: "fts"` or `"title"`, or the title hits filled the page; vector was not attempted |

BM25 (fts, and title hits in every mode) and cosine (vector) scores are
comparable only within one response and within one block. A hybrid
content score is the RRF sum divided by its maximum: 0–1, comparable
across responses, and the reply carries `scoreScale: "unit"`. A reply
without `scoreScale` — hybrid degraded to fts included — carries BM25 or
cosine. The index covers content written while indexing is on — "index
from the next change" (`docs/13-index.md`).

Request errors: `400 request.missing_field` (no `query`),
`400 search.bad_mode`, `400 search.bad_scope` (a scope that is not a
slug `[a-z0-9_-]`, ≤64; an unknown well-formed scope just matches
nothing), `400 request.invalid_field` (`scopes` or `passages` with
`mode: "title"`). `503 index.not_ready` (retryable, `details.spaceId`):
the space's full-text index is being rewritten in place — the first
open after an update, `docs/13-index.md` § Store layout — or not
created yet; the search does not wait for it, and
`index.fts_upgrade.<spaceId>` on the process view shows the rewrite.

### Bundles

A **bundle** is one thing installed into a space — a chat, a
marketplace bundle, an app's setup. It is one root object registered in
the space's registry (the `bundles` dataset on the spaceIndex object;
design in the SDK's [`docs/bundles.md`](https://github.com/anyproto/any-sync-sdk/blob/main/docs/bundles.md)), with every setup object derived
from that root, so one converged id names the whole install.

Clients register their own; the server installs nothing on a client's
behalf. What it does own is the registry mechanics — picking the winner
when two devices install concurrently, and refusing to delete a losing
root before it has stopped arriving — and one id namespace: **ids under
`system:` are the server's**, installed only through its embedded
catalog (§ Catalog, `docs/28-well-known-bundles.md`), so a client
ensure with such an id is `409 bundle.reserved`, before any wait.
Reads, resolve and children on a `system:` id work like on any other.

**Ids under `app:` mark a space for an app**, as `app:<slug>/<use>`. A
limited key installs, resolves, uninstalls and makes children of those of its
own app only, else `403 token.forbidden`. How a tool uses its marks:
`32-local-auth.md` § Asking for a key.

```
POST   /v1/spaces/:spaceId/bundles                        → 200 {bundle, installed}
GET    /v1/spaces/:spaceId/bundles                        → 200 {bundles: [Bundle], synced}
GET    /v1/spaces/:spaceId/bundles/:bundleId              → 200 {bundle, synced}
POST   /v1/spaces/:spaceId/bundles/:bundleId/resolve      → 204
DELETE /v1/spaces/:spaceId/bundles/:bundleId              → 204
POST   /v1/spaces/:spaceId/bundles/:bundleId/children     → 200 {objectId}
```

`Bundle` is `{id, name?, rootId, roots?, losers?, derived?}`.

**Bundle ids carry a slash** (`favorites/v1` — the version suffix is
part of the id, and ids are permanent: a successor install takes a new
one, since record deletes are refused). In a path segment the slash is
percent-encoded: `/bundles/favorites%2Fv1`. Request bodies take the id
verbatim.

**Ensure** (`POST …/bundles`) is adopt-or-install:
`{id, name?, rootType?, rootCollections?, rootProperties?, derived?,
parts?, properties?, xKey?, layout?, hidden?, collection?}`. With a winner already
registered it is a pure read — nothing is written, so a reader or guest
member can resolve an install they could not create — and the reply is
`installed: false`. That flag means "this call registered the install":
a derived adopt can still materialize the root's tree locally (the id
is this device's to mint) and reports `false`, because it registered
nothing. Otherwise the server creates the root object with
the requested type, collections and initial properties, registers it in one change,
and replies `installed: true`; that path is a write, so a member
without write permission gets `403` (use `GET …/bundles/:bundleId`
instead). `name` is stamped as `any.name` on the root. The `id` is the whole
identity — a marketplace id, an app slug, a versioned convention like
`favorites/v1` — so there is no separate provenance field.

**The registry gate.** The registry rides the space's index tree, and
a device that ensures before that tree has reached it reads "nothing
installed" and mints a root competing with the one already out there.
So every bundle call — list, get, install, uninstall, children,
resolve — answers `409 bundle.not_ready` on a space whose registry has
not reached this device, for every role and both root strategies (an
uninstall refuses a member without write permission first):

- A space **created on this device** (`POST /v1/spaces`, or a derived
  space this device created) has its registry from the moment it is
  created. Its bundle calls work at once, with no network.
- A space **downloaded** to this device (a join, or a space another
  device of the account created) has it once its index has arrived by
  sync. Until then the calls answer `409 bundle.not_ready`; retry. The
  check is a local read: it never waits.
- The account's own tech space always passes: an account is open only
  once its tech space was created here or has synced (§ Auth).

Once the registry is here, a device installs against its local view,
offline or not. The gate covers the registry, not the trees it names: a
root or a child can still arrive after it (below). One call answers
without the gate: an ensure for a bundle whose row this device already
holds adopts it from that row, since adopting never installs.

A **1-1 space** is the exception, with a rule of its own. Its index is
never seeded, so installing waits for the registry to converge
(bounded, 30s — 3s when no peer is connected), until a clean head-sync
round and the `synced` rollup. When that wait expires, a **derived**
root installs anyway — there is no competing id it could mint, and
neither side of a 1-1 could otherwise install first — and a created
root is refused with `409 bundle.not_ready`.

Two members, or two devices, that install while apart or at the same
moment each register a root; the registry converges on one winner and
the other appears in `losers` — so **`rootId` is provisional until
the space syncs**, clients re-read after, and resolving the loser is
the protection, not the wait. A winner whose tree has not reached this device
yet is likewise `409 bundle.not_ready` rather than handed out: its id
would reject every write. Retry.

**Derived roots.** `"derived": true` installs the bundle on the root
**derived from its id** instead of a created one. That id is a pure
function of (space, bundle id) — the derived root change carries no
identity, signature or timestamp — so every device and every member
computes it offline, with zero communication. Nothing can fork: each
side registers the same id, the claim set converges to one element and
`losers` stays empty. The reply and every read report `derived: true`.

This is the shape for a space's chat, and the only workable one for a
**1-1**: its ACL owner is a synthetic key nobody holds, so both
participants are writers, and a created root leaves both refused until
they converge. With a derived root each
side installs immediately and they meet on the one object; the two
copies merge like any other CRDT tree.

The price is permanence, in two directions:

- **No uninstall.** any-sync refuses to delete a derived tree, so the
  bundle id stays bound to that root for the space's lifetime. There is
  no reinstall-after-delete escape. Ask for it for setups that must
  exist on both sides of a partition; not for anything a user may
  remove.
- **No migration.** A bundle already installed on a created root is
  ADOPTED, not moved: the reply is `installed: false`, `derived: false`,
  and the created `rootId`. Moving content between roots is the client's
  decision, never a side effect of a flag.

If a created and a derived root are both claimed for one id, the
derived one wins on every device and the created one becomes an
ordinary resolvable loser. The verdict reads only the add-only claim
set, so every device reaches the same one — but **the claim can be
made blind**. In a 1-1, a derived install runs the convergence wait and,
unlike a created one, installs anyway when it expires; if the space
already carried a created install this device had not seen, that claim
demotes it, irreversibly. The demoted root keeps its content and stays
deletable, but the app's pointer moves, which for content that cannot
be merged across objects (chat) amounts to losing it. The wait narrows
that window; installing past it is what lets an offline 1-1 have a chat
at all.

**Bundle-declared definitions.** A bundle may declare a definition on
its root: `parts`, `properties` or an `xKey` make the root a **type**
(`any.type` is the `__type__` marker, `typeId = rootId`, readable
through `GET …/types/:rootId` and its `parts` / `properties` /
`datasets` routes) — or, with `collection: true`, a **collection**
(`__collection__`, `collectionId = rootId`, read through
`GET …/collections/:rootId`). `layout` and `hidden` describe the
definition and ride along (alone they are `400 request.invalid_field`).
A declaring root **hosts itself**: it holds its own
`<rootId>.<propId>` values and the records of its own datasets with no
membership and no flag, and because the marker sits in `any.type` it
never matches `{"any.type": "<rootId>"}` or
`{"any.collections": "<rootId>"}` — one object is both the definition
and its own first user. `rootType` is therefore refused next to a
declaration (`400 request.invalid_field`): a declaring root's type slot
holds the marker.

- `parts: [...]` (the same draft shape as `POST …/types/:typeId/parts`,
  ≤32 entries) declares parts and the datasets under them. A records
  dataset the bundle declares is namespaced to the root: its
  storage collection is `<rootId>_<key>` (read it off `collection` in
  the parts list), and records go through `POST …/upsert` / `…/modify`
  / `…/query[/subscribe]` with that storage collection as `dataset` and
  `objectId` = an object of the type — the root itself included, since a
  definition hosts itself. A part whose dataset names a module and no
  key (`{"module": "editor"}`) makes the root's type own that module's
  canonical storage collection — this is how a client's document bundle gives its
  objects a body, `{"module": "chat"}` a transcript. A part
  naming a module reserved to the server (§ Parts and modules)
  is `400 dataset.module_reserved`. Refused with `collection`
  (`400 request.invalid_field`): a collection has no parts.
- `properties: [...]` (the same draft shape as `POST
  …/types/:typeId/properties`, ≤64 entries, ≤64 KiB) declares the
  definition's columns — the type's, or with `collection` the
  collection's (a wiki's `parentId` / `pos`). Every draft carries an `xKey`, unique in the body
  (`400 request.missing_field` / `400 request.invalid_field`), because
  the **property id is derived from (rootId, xKey)**: two devices that
  install while apart mint ONE column per handle, not the two the
  descriptor model otherwise allows (docs/27-descriptors.md § Handles)
  — a forked tree is not a repairable outcome. Resolve `xKey → propId`
  through `GET …/types/:rootId/properties` (or
  `…/collections/:rootId/properties`); a property added later through
  `POST …/types/:rootId/properties` gets an ordinary id. Each
  draft passes the property gate (kind required, descriptor against
  kind, `meta` narrowed to `index`).
- `xKey` is the definition's handle (the same meaning as on `POST
  …/types`): what a client resolves it by, and what
  `relation.targetTypes` in other declarations name. An xKey **alone**
  declares a marker — a type, or with `collection` a collection, with
  no columns and no parts. Unique among the space's handles, types and
  collections together: an install whose xKey is already held (as an
  xKey or an id, hidden or not) is
  `409 type.xkey_conflict` (`details: {xKey, existingTypeId |
  existingCollectionId, bundleId}`), checked on the install path only
  — an adopted root holds the handle by design and never conflicts
  with itself. A handle the usecase catalog declares is refused on
  install, and on an adopt that would fill it in, the same way
  (`details: {xKey, catalogBundleId, usecase, spaceId, bundleId}`).
  Written on install; a writer's adopt — or the materialize of a
  derived root not yet here — fills in a handle the root lacks unless
  it is a catalog handle the bundle does not declare, and an existing
  handle is never changed.
- `layout` (the type's rendering slice, § Types; refused with
  `collection`) and `hidden` are written with the root's name on
  install. **`hidden` is explicit**: a root that only hosts its
  bundle's records (favourites, an app's setup) should ask for it — a
  listed definition is one a picker offers for other objects, which
  would grant them the bundle's storage collections — while a
  definition other objects use (a page, a wiki) stays listed.
- `collection: true` declares a COLLECTION instead of a type: the
  root's `properties` are its columns, and objects join it through
  `any.collections`. `parts` and `layout` are refused with it — a
  collection has neither.

An install writes the root as **root + up to 3 changes**: one `objects`
change carrying the type (`__type__` or `__collection__` for a
declaring root, `rootType` otherwise), `rootCollections`,
`any.name`, the definition metadata (`type.xkey` / `layout` /
`hidden`, or `collection.xkey` / `hidden`) and the seeded
`rootProperties` values; then, after the
registry row, one `datasets` change when the bundle declares parts and
one `properties` change when it declares properties. Each dataset
lands atomically; a peer may briefly see the parts before the property
definitions. A bundle with no declaration (a bare miniapp) mints its
root through the ordinary object create plus the name stamp. Declared
once on install. An
adopt heals what is **absent** and never patches — parts only on a
root carrying no part declaration at all, properties per handle (a
definition the root lacks is written; one it carries under any id, or
removed through `DELETE …/types/:rootId/properties/:propId` — the
tombstone keeps the id — is left alone, so nothing is doubled or
resurrected). Later evolution is `POST/PATCH/DELETE …/types/:rootId/parts…`,
`…/datasets…` and `…/properties…` — `Ensure` never patches, adds or
resurrects a declaration, and never touches the root's name, layout or
hidden flag once stamped. A malformed declaration (unknown
module, a field on a module dataset, a duplicate key, a property
without an xKey) fails before any root is created. The
declaration combines with `derived: true` or stands alone (a created
root the server mints). `rootCollections` / `rootProperties`
ride every root: a created one with no declaration, a derived one, and
the created root of a declaring request — where they land
in the root's first change next to the marker, so one object is both a
definition and a member of other collections (the wiki root: the
collection its pages are filed under, and a `miniapp`). An owner in
`rootProperties` that is neither `rootType` nor the root's own
declaration is added to `rootCollections`.

Input is bounded and pre-flighted: `id` ≤256 B, `xKey` ≤256 B, `name` ≤1024 B,
`rootCollections` ≤32 entries, `rootProperties` ≤64 KiB, `parts` ≤32
entries / 64 KiB, `properties` ≤64 entries / 64 KiB. `rootType` is
required when the body declares nothing (`400 request.missing_field`;
every object has a type, `page` for a plain document), must name a
type the space has (`400 type.not_found`), and every
`rootCollections` entry a collection it has
(`400 collection.not_found`; either one deleted is `410 object.deleted`)
— the create path would otherwise
drop an unknown id and report success — and property values must fit
their descriptor slug (`400 property.format_violation`); both are
checked BEFORE the root is created, so a rejected request never leaves
an orphan object. Bundle records are **permanent** — the registry
refuses record deletes, so an id is spent for the space's lifetime, and
`roots` only ever grows: deleting a root and re-ensuring appends
another claim rather than replacing one. The registry rides the
eagerly-loaded spaceIndex on every device, so treat ids as a small
fixed vocabulary, not a scratch namespace.

#### Tech-space bundles

Account-level product data — favourites, pinned items, personal
settings — lives in bundles on the account's **tech space**, whose id
`GET /v1/account` returns as `techSpaceId`. The tech space is a valid
`:spaceId` for:

- `bundles` ensure / get / list / resolve — a declaration required
  (`parts`, `properties` or an `xKey`, type or collection; `400
  request.missing_field` otherwise), roots minted by Ensure
  (`rootType` / `rootCollections` / `rootProperties` are `400
  request.invalid_field` — a tech bundle root is its own definition;
  `children` is `405`). The normal shape is the default CREATED root —
  deletable (`DELETE …/bundles/:bundleId` = uninstall; the id then
  reads as not installed and a fresh install works), forking on
  concurrent offline installs and resolving like in any space.
  `derived: true` is the exception: a permanent, uninstallable root,
  justified only when a fork would be unmergeable (chat-like content).
  Records-shaped bundles merge, so they are created;
- `DELETE …/bundles/:bundleId`, the uninstall;
  `DELETE …/objects/:objectId` on a bundle root (the SDK refuses any
  other object) is not: a winner deleted alone leaves its losers
  claimed;
- `GET …/types`, `GET …/types/:rootId`, `GET …/types/:rootId/properties`
  and the `parts…` / `datasets…` (fields and indexes included) /
  `POST|PATCH|DELETE properties…` routes on bundle roots;
- records on bundle roots: `query[/subscribe]`, `modify`, `upsert`,
  `delete-records`, `aggregate`, `objects/query[/subscribe]`,
  `objects/aggregate`; `GET …/objects/:objectId`; `GET …/datasets`;
- `GET` the space (a synthetic row: `spaceType: any.techspace`,
  owner, derived), `sync-status` (space, object, object subscribe),
  `debug`, `sync`.

Everything else — `POST …/objects`, `POST …/types`,
`PATCH …/types/:typeId`,
`…/properties/:objectId…`, members, invites, guest key, ACL, files,
chat, editor, history, search, links, `PATCH`/`DELETE` the space,
settings, `POST /v1/catalog/:usecaseId/setup` — returns
`405 space.unsupported`. On the tech index object
(`spaceIndexObjectId` of the tech row) reads are limited to the
`spaces`, `profile` and `bundles` datasets (guest keys stripped from
`spaces` rows; `identities` stays behind `GET /v1/identities`) and
generic writes are refused.

**Locked reads.** `GET …/bundles` and `GET …/bundles/:bundleId` answer
only from a registry that has reached this device (the registry gate
above): otherwise `409 bundle.not_ready`. So a read that answers is
definitive — an absent bundle is not installed — and its `synced` is
true. `synced: false` remains only in a 1-1 space whose convergence wait
ran out, where absence is provisional. The raw `bundles` dataset via
`POST …/query[/subscribe]` is the live local view.

**Favourites** is a client-registered bundle (`favorites/v1`, created
root, an `entries` part whose records live on the root itself) — a
documented convention, no server code.
Model and client contract: `docs/25-favorites.md`.

**Reads.** `GET …/bundles` lists the live rows;
`GET …/bundles/:bundleId` reads one (`404 bundle.not_found`). Rows are
also readable through the ordinary dataset surface —
`POST /v1/spaces/:spaceId/query` with `{"objectId":
"<spaceIndexObjectId>", "dataset": "bundles"}` — which is how a client
subscribes to live conflict updates. That path is read-only: the SDK
fences the dataset off the generic modify surface so no client can
forge a claim. Raw rows carry the stored `rootId` register and no
`derived` field — the derived-root verdict is applied by
`GET …/bundles[/:bundleId]`, so read those when a bundle may be
derived.

**Children** (`POST …/bundles/:bundleId/children`, `{seed, type,
collections?}`; seed ≤256 B, ≤32 collections — `type` is required
(`400 request.missing_field`) and set on first materialization, collections the child lacks are added on every call)
derive a setup object under the bundle's
current winner: deterministic per (space, root, seed), materialized on
the first call, the same id on every device — a restored device reaches
the whole install from the winner alone — and cascade-deleted with the
root. Seeds are permanent. A child binds to
its parent's tree, so on a member whose copy of the winner has not
landed yet the call is `409 bundle.not_ready` — the same retryable
state Ensure reports — unless the child itself has already synced,
in which case its id comes back. Under a **derived** root the child binds by seed
instead (any-sync rejects a derived object as a parent): same
determinism, same ids everywhere, and the cascade the parent binding
buys is moot on a root that can never be deleted.

**Conflicts.** `losers` is the live conflict set: claimed roots that
are neither the winner nor already deleted. Non-empty means two devices
installed concurrently and the loser may hold real content, so cleanup
is the client's call: merge what matters out of the losing root and its
children, then `POST …/bundles/:bundleId/resolve` with
`{loserRootId}`, which cascade-deletes it. The server never merges —
only the client knows what the content means.

What the server does enforce is timing. A losing root arrives change by
change, so a merge made from a half-arrived tree is a half-merge:
resolve is refused with `409 bundle.loser_not_ready` until the SDK
reports the root fully **synced** — an unknown or still-syncing tree
never qualifies — and it has been observed as a loser for a grace
period (5 min). The clock starts when the conflict first became
visible on this device (any `GET …/bundles[/:id]` counts), not at the
first resolve call. A restart restarts the clock,
which only ever delays a deletion.

After a timing refusal the server keeps retrying in the background —
one loop per losing root however often you poll, in-memory and dropped
on restart, so clients retry too. Resolving the winner, or a root never
claimed for the bundle, is `409 bundle.not_loser`; a root already
resolved returns 204 — the call is idempotent.

**Uninstall** (`DELETE …/bundles/:bundleId`) deletes the install:
every losing root, then the winner, and only once every one of them is
on this device, so a refusal deletes nothing. The claim set is
add-only, so deleting the winner object alone
(`DELETE …/objects/:rootId`) also reads as uninstalled but leaves its
live losers claimed: the next install inherits them as losers, and a
client's fork merge brings their content back. Losers go first, so a
device that sees the bundle as uninstalled never finds a loser left
behind, and the next ensure mints a fresh root with no losers.
Idempotent: a bundle whose winner is already dead still gets its
losers swept, and 204 either way, so call it without a `GET` first: a
row whose winner died through the object route reads 404 on `GET` and
204 here. An uninstall discards, so unlike resolve it has no grace: a
loser is deleted at the head this device holds. An uninstall made
while apart from another device's install of the same id deletes what
this device has seen; the other install arrives as a live claim the
next install inherits as a loser (**Conflicts** above), and the next
uninstall takes it. `403 space.read_only` for a member without write
permission, then the registry gate:
`409 bundle.not_ready` until the space's registry has reached this
device. Then `404 bundle.not_found` for a
bundle the registry does not list, `409 bundle.not_ready` while the
winner's tree has not reached this device,
`409 bundle.loser_not_ready` while a loser's tree has not (any-sync's
settings delete needs the local head; retry),
`409 object.derived_undeletable` for a derived install.

**Restore.** A device that logs in to an account serves nothing until
the account's space list has synced (§ Auth), and then refuses bundle
calls on each space until that space's registry has arrived (the
registry gate). So a client ensuring right after a login adopts what the
account already has instead of installing next to it. The server
installs nothing and deletes nothing itself.

**Agreeing who installs.** Nothing stops two members from ensuring the
same bundle; the registry converges and reports a loser. Clients that
want to avoid the conflict either agree on one installer out of band,
or ask for a `derived` root — the id both would compute anyway, which
is what the catalog's general chat does.

### Catalog

The server's own well-known bundles: a yaml catalog embedded in the
binary, grouped into **usecases** — a set of bundles installed together
plus `requires`, the usecases that must be present first. Every bundle
is one root under a permanent `system:<name>/v<n>` id,
declaring a `type` objects have, a `collection` they are filed under, a
`miniapp` the client opens (the root is filed under the built-in
`miniapp` collection with `bundle` = its id), `parts`
(records on the root), or several of those — in any combination but
type with collection, or collection with parts; the general chat is the
one `derived` root. A bundle another one `supersedes` is listed with
`superseded: true`. The catalog is read-only over HTTP, validated at
build time (`make catalog-validate`, CI, boot refusal), and installs
nothing unless a client asks. Full client contract — model, setup
semantics, handles, rendering, forks, evolution, the shipped entries —
in `docs/28-well-known-bundles.md`.

**The catalog is the source of truth for a well-known app's
definitions.** A bundle declares everything its app needs — the miniapp
root and the types, collections, properties and datasets its content
uses — so every client,
device and agent that sets the usecase up resolves the same ids. A
client must not mint its own type or collection for an app that ships
with the product: minting by xKey converges only by luck and races on
`409 type.xkey_conflict`. Resolve from the setup reply or the bundle
registry instead.

Account-scoped, behind the auth guard, outside the space group:

```
GET  /v1/catalog                    → 200 {usecases: [CatalogUsecase]}
GET  /v1/catalog/:usecaseId         → 200 CatalogUsecase            404 catalog.not_found
POST /v1/catalog/:usecaseId/setup   → 200 CatalogSetupResponse
     {spaceId}
```

`CatalogUsecase` is the entry as the catalog declares it — `{id, name,
description?, requires?, bundles: [{id, name, description?, derived?,
hidden?, type?: {xKey, layout?, properties?},
collection?: {xKey, properties?}, miniapp?, parts?}]}` — `type` and
`collection` exclusive, a collection taking neither `layout` nor
`parts`; property and part entries in the `POST
…/types/:typeId/properties` / `…/parts` draft shapes. Usecase ids are slugs and need
no encoding in the path.

**Setup** resolves the usecase's transitive dependency closure
(dependencies first, deterministic), runs the registry gate ONCE
for the whole list, then per bundle the § Bundles
adopt-or-install: a live winner is adopted (a pure read; a writer's
adopt also heals what the root lacks — a property by handle, a
`choice` option key the catalog gained, a `miniapp` value, filing the
root under the built-in `miniapp` collection first when it is not yet a
member — and
never overwrites what it has), otherwise the handle check runs (no type
or collection in the space
may already hold the bundle's xKey — `409 type.xkey_conflict`, install
path only, its message naming the rename that frees the handle) and the root is minted with everything the bundle declares
(root + up to 3 changes). Idempotent: a second call adopts everything. A
heal that fails (a permission or sync race) is not an error: the setup
still answers 200 and the next setup retries it. A
failure mid-walk leaves the dependencies it installed, names the step
in `details.usecase` / `details.bundleId`, and the next call resumes.
Readers adopt, writers install; on a space whose registry has not
reached this device the setup is `409 bundle.not_ready` for everyone.

```jsonc
// CatalogSetupResponse — every bundle the call touched, dependencies
// first, the requested usecase's bundles last
{ "usecase": "contact",
  "bundles": [ { "usecase": "people", "id": "system:profile/v1",
                 "bundle": { "id": "system:profile/v1", "rootId": "…", "roots": ["…"] },
                 "installed": true, "typeId": "<rootId>", "properties": {} },
               { "usecase": "people", "id": "system:person/v2",
                 "installed": true, "collectionId": "<rootId>", "properties": { "email": "<propId>", "…": "…" } },
               { "usecase": "people", "id": "system:organization/v2", "…": "…" },
               { "usecase": "contact", "id": "system:contact/v1",
                 "installed": true, "collectionId": "<rootId>", "properties": { "status": "<propId>", "…": "…" } } ] }
```

`typeId` (the root id) is present when the bundle declares a type —
`type` or `parts` — and `collectionId` when it declares a
`collection`; `properties` (every property on the root with an xKey,
xKey → propId) rides either. `miniapp` echoes the values a miniapp
bundle declares, `bundle` filled in; `installed` reports whether THIS
call registered the root. Which usecases a space has is read off
`GET …/bundles` — every member row is there under its `system:` id.

Errors: `404 catalog.not_found` (`details.usecaseId`);
`400 request.missing_field` (no `spaceId`); `405 space.unsupported`
(the tech space is not a setup target); the space errors; per bundle
the § Bundles set — `409 bundle.not_ready`, `403` for a member without
write permission on an install, `409 type.xkey_conflict`
(`details.xKey`, and `details.existingTypeId` or
`details.existingCollectionId` by the holder's surface; the message
names the rename that frees the handle). Every error of the walk
carries `details.spaceId`, `details.usecaseId`, and for a failing
step `details.usecase` + `details.bundleId`. A client `POST …/bundles`
with a `system:` id stays `409 bundle.reserved`. CLI: `any catalog
list | get | setup`.

### Objects

| Method | Path                                                      | Purpose                            |
|--------|-----------------------------------------------------------|------------------------------------|
| POST   | `/v1/spaces/:spaceId/objects`                             | `Objects.Create`                   |
| POST   | `/v1/spaces/:spaceId/objects/query`                       | `Space.QueryObjects.Snapshot`      |
| POST   | `/v1/spaces/:spaceId/objects/query/subscribe`             | `Space.QueryObjects.Subscribe` (SSE) |
| POST   | `/v1/spaces/:spaceId/objects/aggregate`                   | `Space.AggregateObjects` (pipeline) |
| GET    | `/v1/spaces/:spaceId/objects/:objectId`                   | `Objects.Get` — the objects row; `404 object.not_found` / `410 object.deleted` |
| DELETE | `/v1/spaces/:spaceId/objects/:objectId`                   | `Objects.Delete`                   |
| GET    | `/v1/spaces/:spaceId/objects/:objectId/backlinks`         | what links here — the link index (no SDK method, § Links and backlinks) |
| GET    | `/v1/spaces/:spaceId/objects/:objectId/links`             | what this links to — the link index |
| GET    | `/v1/backlinks?target=…`                                  | backlinks across every indexed space (account-scoped) |
| GET    | `/v1/spaces/:spaceId/objects/:objectId/editor/:collection/markdown`        | render blocks as markdown |
| PUT    | `/v1/spaces/:spaceId/objects/:objectId/editor/:collection/markdown`        | bulk parse markdown → blocks |
| PATCH  | `/v1/spaces/:spaceId/objects/:objectId/editor/:collection/markdown`        | targeted oldText → newText replacements |
| POST   | `/v1/spaces/:spaceId/objects/:objectId/editor/:collection/markdown/append` | append markdown at tail (no read/diff) |
| POST   | `/v1/spaces/:spaceId/objects/:objectId/editor/:collection/blocks`          | create one block         |
| PATCH  | `/v1/spaces/:spaceId/objects/:objectId/editor/:collection/blocks/:blockId` | $set / $unset one block  |
| DELETE | `/v1/spaces/:spaceId/objects/:objectId/editor/:collection/blocks/:blockId` | tombstone one block      |

Object bodies are stored as a tree of atomic blocks in an **editor
storage collection** (one record per block) served by the compiled-in
`editor` module, and exposed through the `…/editor/:collection/**`
route namespace. `:collection` is the storage collection a type's part
declared with `{"module": "editor"}` (§ Parts and modules): the canonical
`editor_blocks` for a part whose editor dataset names no other key —
the body every document type addresses, so an object that changes from one document
type to another keeps its body — or a
namespaced `<typeId>_<key>` instance for a part that wants its own
editor (the catalog's `meeting`: its notes are the canonical body, its
summary a second editor at `<typeId>_summary`). An object holds a
storage collection only while its type declares it: a
write into one the object's type does not declare is `400
dataset.not_declared` (set the type first — the write never sets
one); a `:collection` no editor part in the space declares is `404
dataset.not_found`. The built-in `page` type (§ Built-in hidden type:
`page`)
is the plain document — hidden, its `body` part on this storage
collection; a
client with its own document types declares them with an editor part,
registered as a bundle so every peer lands on one, and an object
carrying both has one body. The atomic surface is the three
`…/blocks` endpoints; the `…/markdown` routes are a lossless
import/export layer over the same collection for LLM tools, "Export as
.md" / "Import .md" flows, and programmatic API users that don't want
to walk the block tree. Liveness goes through the per-object
query/subscribe endpoint with `dataset=<collection>`.

The `editor/markdown` routes are aggregating endpoints (each one
bundles several SDK calls), an exception to the "endpoints map 1:1
onto SDK methods" rule. `GET` → `{"content": "…", "version": "…"}`:
every top-level block rendered to its canonical markdown and joined
with `\n\n` (see *Empty paragraphs* below for the blank-line rule),
plus the document version (*Versions and conflicts* below). A code
block renders with a backtick fence one longer than the longest run of
three or more backticks in its text, and three at least, so no line of
its text closes it. Front matter — a first line exactly `---`, then
lines that are each blank or YAML-shaped — a key line (a bare key of
letters and digits in any script, `_`, `.` and `-`, no spaces, or a
quoted key, then `:` and a space or the end of the line), a `- ` list
item, or an indented line — the first of them a key line, up to a line
exactly `---` or `...`, with at most 64 KiB between the delimiters —
is one `front_matter` block whose `text` is the lines between the
delimiters, verbatim; it renders between two `---` lines, so a `...`
closer reads back as `---`. Only a whole-document write (`PUT`,
`PATCH`) recognises it, and only on the first line: anywhere else,
with any other line before the closer (a heading, a list or quote
marker, a table row, prose, a fence; a blank second line makes the
`---` a divider), without a closer, over the size, or in content
appended to a page that already has blocks those lines are ordinary
markdown. A `front_matter` block that is not first, or whose text
would not read back as front matter, renders as a `yaml` code block,
and the next whole-document save of that rendering stores it as one. A
page whose first block opens with `---` but is not front matter
renders a lone `---` block that would close it as `***`. Its GET can
still read back as front matter when the rendering is YAML-shaped up
to a later line that is exactly `---` or `...` — a list item written
`* x` renders as `- x`, a paragraph `---\na: b\n---` becomes the first
block once the block above it is deleted. Re-saving that GET converts
those blocks into one `front_matter` block once; after that it is
stable.
`PUT`
takes `{"content": "…", "ifVersion": "…"}`, parses `content`, diffs it
against the current block tree by (type + position + text), and emits
per-block create / update / delete ops through the same write path the
`…/blocks` routes use, so the same collection events fire. An update
writes only the fields that changed, and of `style` only the keys the
markdown expresses for the block's type — `level` on a heading,
`ordered` and `number` on a list item, `checked` on a checklist item,
`lang` on code. Any other style key, set through `…/blocks`, is kept.
That holds while the diff matches a block as an update: a block
rewritten past recognition, or moved, is deleted and created anew, and
the new one has a new id and only the parsed style. Nested blocks of a
block the save deletes stay, as orphans the `…/blocks` routes still
reach.
A heading's closing sequence, a trailing run of `#` that is its whole
text or follows a space or tab, is dropped on parse; a run that ends a
word (`C#`) or follows a backslash (`\#`) is text. A heading whose text
ends in a run that would read as a closing sequence renders with a real
closing sequence after it (`Title ##` renders as `## Title ## ##`), so
the parse drops the added run and keeps the text as stored.
`PUT` replies with `{"inserted": [...],
"updated": [...], "deleted": [...], "unchanged": N, "version": "…"}`
where the slices contain block ids. A block whose text is over the
per-block cap (64 KiB) is `400 markdown.block_too_large` on every
markdown write, and nothing is written.

##### Versions and conflicts

`version` names one state of the document. Any write to a record in
the object's editor collection moves it: a text or style change, a
field the markdown does not render, a nested block, a block delete.
Reads never move it. It is opaque and valid only against the server
that issued it, and only within one run of it: a restart, a crash
included, can renumber the sequence a version is built from, so a
version from before the restart may match a different state. When
`startedAt` in `GET /v1/health` changes, re-read the document with
`GET` before the next save.

`PUT` diffs `content` against the blocks the server holds now, so a
save built from an older read would revert whatever changed since.
`ifVersion` prevents that: it is the `version` of the body the edit
started from, and the `PUT` writes only while the document is still
at it. Otherwise the reply is `409 markdown.conflict`, nothing is
written, and `details` carry the current `content` and `version`:
merge the edit into `details.content` and `PUT` again with
`ifVersion: details.version`.

```json
{ "error": { "code": "markdown.conflict",
             "message": "the body changed — merge details.content and retry with details.version",
             "details": { "content": "…", "version": "…" } } }
```

A `200` carries the `version` of the body as saved, which is the next
save's `ifVersion` — consecutive saves chain without a `GET`. A `PUT`
without `ifVersion` still returns `version`; the other markdown routes
answer without one.

A save is one change, written only if the document is unchanged since
the read its diff was computed from. The check and the write are one
step in the SDK, under the lock every writer of the object takes, so a
write landing in between — another markdown save, a `…/blocks` call, a
change synced from another device — makes a `PUT` with `ifVersion`
answer `409` with nothing written. A `PUT` without `ifVersion` and a
`PATCH` are redone against the new state instead; when other writers
keep landing first, the last attempt is written without the check.

`PATCH …/editor/:collection/markdown` is the surgical variant of `PUT` — for
callers (LLM agents above all) that know the *text* they want changed
but not the block ids. The body is a batch of exact-match
replacements against the rendered document:

```json
{ "edits": [
    { "oldText": "- [ ] Children of Time",
      "newText": "- [x] Children of Time" },
    { "oldText": "typo", "newText": "fixed", "replaceAll": true }
] }
```

The server renders the current canonical markdown (the exact bytes
`GET` returns), resolves every edit against it, splices the
replacements, and feeds the result through `PUT`'s diff pipeline — so
a checkbox tick lands as a single `$set style.checked` on the matched
block, ids and untouched blocks stay stable, and the reply is `PUT`'s
shape without `version`. Matching rules:

- Every `oldText` matches against the ORIGINAL document,
  independently of the other edits; matched regions must not overlap.
- Without `replaceAll` the match must be unique. `newText` may be
  empty (deletes the matched text). When the match is a whole block,
  the deletion takes one blank-line separator with it, so removing a
  block leaves its neighbours adjacent rather than leaving empty
  paragraphs behind; empty paragraphs that were already there stay.
- Exact match first; on zero hits a whole-line fuzzy fallback
  retries with unicode punctuation folded to ASCII (curly quotes,
  dash family, NBSP; NFKC) and trailing whitespace ignored. A
  mid-line fragment is never fuzzy-matched — re-`GET` and quote
  exactly instead.
- All-or-nothing: any failing edit rejects the whole request with a
  `markdown.*` error (400) and nothing is written. Edits that produce
  byte-identical content are a 200 no-op — ticking an already-ticked
  box is idempotent.

| Error code | Meaning / recovery |
|------------|--------------------|
| `markdown.no_match` | `edits[i].oldText` not in the current rendering — `GET` and quote the exact text (details: `editIndex`) |
| `markdown.ambiguous_match` | occurs more than once without `replaceAll` — add surrounding context or set `replaceAll` (details: `editIndex`, `occurrences`) |
| `markdown.overlapping_edits` | two edits matched intersecting text — merge them into one edit (details: `editIndices`) |

An empty `edits` array or an edit without `oldText` is
`400 request.missing_field`. Because the match runs server-side against
the current state, a stale quote fails loudly instead of silently
reverting concurrent edits elsewhere in the document, and the caller
ships O(edit) bytes instead of O(document) — use `PATCH`, not a
client-side `GET → string-replace → PUT`.

`POST …/editor/:collection/markdown/append` is the append-only fast path. It
parses the supplied `{"content": "..."}` — as the start of the document,
front matter included, when the page has no blocks yet; as a fragment
otherwise — looks up only the tail
position (one indexed `-nav.pos` query, never the existing block
bodies), allocates lexids past the last block, and creates every
parsed block in a single ModifyBatch. Cost is O(appended content),
independent of how large the document already is — unlike `PUT`, which
renders and diffs the whole document on every call. The reply uses the
same shape as `PUT` with only `inserted` populated (`updated` and
`deleted` are always empty, and there is no `version`). Trade-offs the caller accepts: it is
purely additive (no update/delete, and it will create a block
identical to an existing one), and it inserts no leading separator —
`content` is appended structurally after the current last block.
Empty/blank content is a 200 no-op. Use this for grow-by-append pages
(e.g. agent debug logs that append every turn); a run of N appends is
O(N) here versus O(N²) through `PUT`.

##### Empty paragraphs

An empty paragraph is a real block — a `paragraph` record with
`text: ""` — and blank lines are how the markdown routes carry it.
The rule, applied by both `PUT` (parse) and `GET` (render), so the
two are exact inverses:

- **Between two content blocks**: one blank line is the plain
  separator; **every blank line beyond it is one empty paragraph**.
  `alpha\n\nbeta` is two blocks; `alpha\n\n\nbeta` is two blocks with
  one empty paragraph between them.
- **At either edge**: a leading or trailing run has no separator to
  build on, so **every one of its blank lines is an empty paragraph**
  — with one exception below. The same holds for a document that is
  blank throughout.
- **A single trailing newline is a terminator, not content.**
  `alpha\n` is one block, byte-identical on read-back to `alpha`.
  A trailing empty paragraph therefore renders as `alpha\n\n`.

Consequences worth designing against:

- `GET` after `PUT` returns the same bytes for any document expressed
  in this form, and re-`PUT`ting a `GET` writes nothing (`unchanged`
  equals the block count) apart from the front matter cases above. A
  client that hydrates from `GET` will not see its own save come back
  reshaped.
- The encoding is **ours, not CommonMark's**: every other markdown
  renderer collapses blank runs. Content that round-trips through an
  external tool, a paste, or a client that does not implement this
  rule loses its empty paragraphs. Editors that want them preserved
  must both emit and parse blank runs this way.
- `POST …/editor/:collection/markdown/append` is the exception: a fragment is
  positioned by the append itself, so blank lines wrapping it are
  framing and are dropped. Empty paragraphs *between* the fragment's
  own blocks are kept, and blank-only content stays a 200 no-op.

#### Blocks

One record per block, stored in the object's editor collection
(`editor_blocks`, or a namespaced instance — `:collection` in every
route below; the examples use the canonical name). Nest via
`nav.parentId`; order siblings via `nav.pos` (lexid). Wire shape:

```json
{
  "id":    "<auto-derived from changeId>",
  "_ver":  { "id": "<creation VersionId>", "<path>": "<VersionId>", ... },
  "type":  "paragraph" | "heading" | "list_item" |
           "check_list_item" | "code" | "quote" |
           "divider" | "html" | "table" | "image" |
           "front_matter",
  "style": { "level": 1..6,         /* heading */
             "ordered": true|false, /* list_item */
             "number":  10,         /* ordered list_item; omitted when 1 */
             "checked": true|false, /* check_list_item */
             "lang":    "go" },     /* code */
  "text":  "**bold** inline markdown",
  "nav":   { "parentId": "<blockId>" | "",
             "pos":      "<lexid>" }
}
```

`text` is INLINE markdown only — bold, italic, inline code, links,
strikethrough. Block-level syntax (heading hashes, list bullets,
fences, quote `>` prefixes) lives in `type` + `style` instead so
clients render blocks structurally without re-parsing. A
`front_matter` block is a page's leading metadata (YAML between `---`
lines in the markdown); its `text` is the lines between the
delimiters, verbatim.

An ordered list item renders with its own `style.number` (1 when
absent). A list item's continuation lines stay in its `text`, indented
for the marker it renders with: the markdown bridge moves them left by
the columns a wider written marker added (extra spacing, indentation,
leading zeros), so they keep their place under `N. `.

##### Read blocks

Reads go through the per-object query primitive with
`dataset=editor_blocks`:

```
POST /v1/spaces/:spaceId/query
{ "objectId": "<oid>",
  "dataset":  "editor_blocks",
  "sort":     ["nav.pos", "id"] }
```

Each record carries `id`, `_ver`, `type`, `style`, `text`, `nav`.
`_ver.id` is the block's creation marker, never bumped by an edit; an
edit stamps `_ver.<path>` for the paths it wrote.
Records sort by `nav.pos`, then `id` (flat order, not DFS — clients
that want DFS reconstruct the tree by grouping children under each
`nav.parentId`). Empty `records` array when the object has no body
blocks yet.

##### Create

`POST /v1/spaces/:spaceId/objects/:objectId/editor/editor_blocks/blocks`

```json
{ "type":  "paragraph",
  "style": {"level": 2},
  "text":  "hello",
  "nav":   {"parentId": "<blockId>", "pos": "<lexid>"} }
```

`type` is required (non-empty, ≤ 64 bytes; empty is
`400 blocks.type_required`). `style` is an open-ended object — the
handler accepts any sub-keys. `text` is inline markdown, ≤ 64 KiB.
`nav.parentId` defaults to `""` (top-level); `nav.pos` defaults to
the next lexid past the parent's current max (queried server-side at
create time). Returns 201 with the shared write result
`{versionId, changeId, recordIds}` — `recordIds[0]` is the
server-allocated block id. Read the block back via `POST /query` with
`dataset=editor_blocks` (see § Write responses).

##### Patch

`PATCH /v1/spaces/:spaceId/objects/:objectId/editor/editor_blocks/blocks/:blockId`

```json
{ "set":   { "text": "...", "style.level": 2 },
  "unset": ["style.checked"] }
```

Each key in `set` is a dotted field path applied as one `$set` op.
Each entry in `unset` is a dotted path applied as one `$unset`. Both
fields are optional; an empty patch is a no-op — no change is produced,
so the result carries `recordIds=[blockId]` with an empty `versionId`.
All ops land in a single any-sync change (one VersionId). An unknown
`blockId` is `404 blocks.not_found`.

Required fields cannot be `$unset`-ed (`type`, `nav`, `nav.parentId`,
`nav.pos`), and only `type`, `text`, `style[.<key>]` and
`nav[.parentId|.pos]` are writable — the handler rejects any other op;
the request then answers an error while the change's other ops still
land.

Note on path syntax: dotted-string keys (`"style.level": 2`) are
parsed as one anyenc field path, NOT as nested objects. Use
`"style.level"` to touch a single sub-field; use `"style": {"level":2}`
only when you want to replace the entire `style` object whole-cloth.

Response: `200` with the shared write result (`recordIds=[blockId]`,
§ Write responses).

##### Delete

`DELETE /v1/spaces/:spaceId/objects/:objectId/editor/editor_blocks/blocks/:blockId`
→ 200 with the shared write result `{versionId, changeId, recordIds}`
(`recordIds=[blockId]`). Tombstones the record (sticky — re-creating
the same id is rejected). Children of the deleted block are NOT
cascaded; the client deletes the descendants explicitly.

##### Subscribe

Liveness goes through the per-object windowed query/subscribe endpoint
with `dataset=editor_blocks`:

```
POST /v1/spaces/:spaceId/query/subscribe
{ "objectId": "<oid>", "dataset": "editor_blocks", "sort": ["nav.pos", "id"] }
```

`changes` frames carry `added` / `updated` / `removed` for blocks
entering, mutating, or leaving the visible window. `added` records
include the full block as `doc` plus its per-field ops; `updated`
records carry the post-apply doc and the ops that triggered the
change; `removed` carries `{id, reason}`. The same events fire whether
the change originated from a `…/blocks` call or a `…/markdown`
rewrite. See `04-events.md`.

#### Create an object

`POST /v1/spaces/:spaceId/objects` takes four keys:

```json
{
  "type": "<typeId>",
  "collections": ["<collectionId>"],
  "initialProperties": { "<ownerId>": { "<propId>": "..." } },
  "from": "<objectId>"
}
```

`type` is the object's one type (§ Types), `collections` the
collections it is filed under (§ Collections), and every key of
`initialProperties` is an **owner**: the type or one of the
collections, whose namespace the values land in. `type` is required
(`400 request.missing_field`; `page` for a plain document) unless
`from` is set; the other keys are optional.

`from` names an object to **copy**: the new object takes the source's
type, its collections minus the built-in markers (`miniapp`, `bin`,
`template`), its synced `any.*` values, the declared values under the
source's type and its own non-marker collections (a collection the
request adds brings no values) and the records of every dataset the
source's type declares through its parts, except a chat's: a transcript
is its authors' and never travels (§ Chat).
`type` must then be absent or equal to the source's
(`400 template.type_mismatch`), `collections` are added to the copied
ones and `initialProperties` are written over the copied values. A
source filed under `template` is a template: the row is stamped
`any.template: {id, version}` (§ Built-in collections,
`docs/31-templates.md`); any other source keeps the stamp it has. An
unknown source, or one whose row has not synced here yet, is
`404 object.not_found`, a deleted one `410 object.deleted`, a
definition's own row `400 membership.meta_type`, and a record of the
source its dataset refuses today `409 template.record_refused` (the
half copy is deleted; a delete that fails too is logged and the object
stays).

These four keys are the **whole** create vocabulary. Any other
top-level key — a bare owner group like `"any"`, a top-level `"name"`,
a typo — is `400 request.unknown_field` naming the accepted set and
where the value belongs: object properties always ride
`initialProperties` keyed by owner
(`{"initialProperties": {"any": {"name": "Dune"}}}`). Shape is
enforced per field too (`type` and `from` strings, `collections` an
array, `initialProperties` an object, every `initialProperties` group
an object of `{propertyId: value}`) → `400 request.schema`. Nothing is
added to the body server-side, and the one thing dropped from it is
membership written as a value — `initialProperties.any.type` and
`any.collections` are ignored: the object gets exactly the type and
collections the top-level keys name, or copies with `from`. Initial
values pass the descriptor value gate
(`400 property.format_violation`, § Types), and a type that declares a
reserved module is refused (`400 type.reserved_carrier`, § Parts and
modules), and so is a meta id as `type` — `any`, `type`, `collection`
or `spaceIndex` (`400 membership.meta_type`). → `201 {"objectId": "…"}`.

`GET …/objects/:objectId` → `{objectId, record}` — the object's row
from the `objects` storage collection: `any.type`, `any.collections`
and its property values (§ Data plane).

#### The wiki tree

The space's tree is the catalog usecase `wiki` (§ Catalog,
`docs/28-well-known-bundles.md`) — no built-in type, nothing stamped
on create, no tree endpoint. A client sets it up once per space and
keeps the reply:

```
POST /v1/catalog/wiki/setup   {"spaceId": "<spaceId>"}
→ the bundles[] entry with id "system:wiki/v1":
    collectionId          # <wikiCollectionId>
    properties.parentId   # <parentIdPropId> — string; "" = top level
    properties.pos        # <posPropId>      — lexid string; orders siblings
    properties.folder     # <folderPropId>   — boolean
```

An object is in the tree only while it is filed under the wiki
collection; its placement is three ordinary property values at
`<wikiCollectionId>.<propId>`, written like any other property. A page
in the tree has `page` as its type for the body and the wiki
collection for its place:

```
POST /v1/spaces/:spaceId/objects
{
  "type": "page",
  "collections": ["<wikiCollectionId>"],
  "initialProperties": {
    "<wikiCollectionId>": { "<parentIdPropId>": "", "<posPropId>": "a0", "<folderPropId>": false }
  }
}
```

A folder is the same create with `<folderPropId>` `true`. What type a tree object has is the client's choice — the wiki
collection only places it. A row that opens one of the client's
Library pages is not an object but a record of the `library-rows`
usecase, merged into the tree by the same `parentId` and `pos`
(`28-well-known-bundles.md` § Library rows).

Children of a node, in order (`""` as the parent lists the top level):

```
POST /v1/spaces/:spaceId/objects/query
{
  "filter": { "$and": [ { "<wikiCollectionId>.<parentIdPropId>": "<parentObjectId>" },
                        { "any.collections": "<wikiCollectionId>" },
                        { "any.collections": { "$nin": ["bin", "template"] } } ] },
  "sort":   [ "<wikiCollectionId>.<posPropId>", "id" ],
  "limit":  50
}
```

Library rows merge in by the order `28-well-known-bundles.md`
§ Library rows gives, once the level is read past them.

The columns are ordinary properties: unindexed on the `objects`
storage collection (a scan, `09-query.md` § Indexes); `parentId` and `pos` are
kept out of search with `meta.index: none` and are plain strings
rather than relations, so `/backlinks` never reports a parent link
(`folder`, a boolean, is never indexed at all).

**`pos` is the client's.** The server allocates nothing: the client
computes every position with the lexid allocator the editor's blocks
use (alphabet `CharsAllNoEscape`, block size 4, step 100 — match the
Go side byte-for-byte): past the last sibling on create, between two
siblings on a drop. No write needs a server round-trip to pick one.

#### Moves (drag-and-drop)

A move is one property write in the wiki collection's namespace — no
dedicated route. To relocate `oid` under `newParent` at lexid `p`:

```
POST /v1/spaces/:spaceId/properties/:oid/set/<wikiCollectionId>
{ "patch": { "<parentIdPropId>": "<newParent>", "<posPropId>": "<p>" } }
```

Both fields land in one DAG change; a reorder inside the same parent
patches `pos` alone.

#### Object deletion

`DELETE /v1/spaces/:spaceId/objects/:objectId` is a single
`Objects.Delete` call → `204`. The object's row leaves the `objects`
storage collection, so it disappears from `objects/query` and leaves every
`objects/query/subscribe` window as a `removed` entry with
`reason: "deleted"` — the signal subscribers use to drop the id from
local state. See `04-events.md`.

Deleting a collection's own object deletes the collection; its
members keep the id (§ Collections).

A **derived** object is permanent — any bundle root installed with
`derived: true`, so the general chat (§ Bundles → Derived roots) —
and answers `409 object.derived_undeletable`; the row stays readable.
An unknown id is `404 sdk.not_found`, an already-deleted one
`410 object.deleted`, a reader or guest `403 space.read_only`, and a non-root id on the tech space
`405 space.unsupported`.

#### Links and backlinks

Three reads over the server's **link index** — the edges the search
indexer extracts from every record next to its text (`docs/13-index.md`
§ Links). Like `/search`, a consumer-side exception to the 1:1 rule:
the SDK has no reverse index. All three answer `409 index.disabled`
when `index.enabled` is off, and reflect a write after the indexer's
debounce (a few hundred ms), never inside the write.

An **edge** is a source place, a kind and a canonical target:

```json
{
  "source": {"spaceId": "…", "objectId": "P", "dataset": "editor_blocks", "recordId": "blk_a"},
  "kind":   "link",
  "target": {"uri": "any://o/<sp>/X/editor_blocks/blk_z", "kind": "o", "spaceId": "<sp>",
             "objectId": "X", "dataset": "editor_blocks", "recordId": "blk_z"}
}
```

`source.dataset` is the storage collection the reference was found in
— a module or runtime one, or the virtual `prop` for a property
value, where `recordId` is the property id and `source.typeId` the
owner declaring it, the object's type or one of its collections (the
value lives at `record[ownerId][propId]`).
`source.field` names the field of a runtime record the reference was
read from. `target` carries `uri`, `kind` and the ids its kind has
(`spaceId`, `objectId`, `dataset`, `recordId`, `propId`, `identity`,
`fileId`); an identity target has no `spaceId`.
`kind` is one of
`mention` (an identity in text), `link` (an object, record, value or
file reference in text or a chat attachment), `card` (an editor
paragraph that is exactly one whole-line link to an object or file),
`embed` (the editor's synced-block reference) and `relation` (a
value of a link-bearing property or field); the set is open. `target`
is the canonical form (`docs/19-links.md`): the object key for an
object, the record path for a block or message, `p` / `u` / `f` for a
value, an identity, a file.

- `GET /v1/spaces/:spaceId/objects/:objectId/backlinks` —
  `{"object": [edge…], "parts": [edge…]}`: `object` holds the edges
  pointing at the object itself, `parts` those pointing at one of its
  records or property values (a block link stays a block link; the
  parent is not counted twice). `?record=<id>&dataset=<collection>` or
  `?prop=<propId>` narrows to one part — then `object` holds that
  part's edges and `parts` is empty. `?kind=` (repeatable) keeps only
  those kinds; `?limit=` caps the reply (default and max 500; a larger
  value clamps) — the cap applies to the read before the split, and
  `"truncated": true` says it was hit; there is no continuation. No
  existence check on a full id: an unknown or unreferenced one answers
  empty lists.
- `GET /v1/spaces/:spaceId/objects/:objectId/links` — `{"links":
  [edge…], "truncated"?}`, the edges whose source is the object; the
  same narrowing selects one record's or one value's edges, and
  `?dataset=` alone one storage collection's.
- `GET /v1/backlinks?target=<uri>` — `{"spaces": [{"spaceId",
  "object", "parts", "truncated"?}…]}`: the edges pointing at one target from every
  space this device indexes, one entry per space with an edge. The
  target must be a global form (`any://o/<sp>/…`, `any://u/…`,
  `any://f/…`, `any://p/…`); the bare in-space form is
  `400 request.invalid_field`. The device holds only spaces this
  account is a member of, so the read is access-filtered by
  construction.

Liveness: after a page changes edges the server publishes one
device-scope `links.updated` event naming the targets whose backlinks
moved — at most 200, `truncated: true` past that (`docs/21-events.md`);
a panel re-reads on it. Only live
references count: a deleted record, a cleared value, the values of a
type or collection the object no longer has, and a deleted object all
drop their edges. The wiki tree's
`parentId` is a plain string, not a link — query children directly
(§ The wiki tree). Client recipe: `docs/08-clients.md` § 15.

### Data plane

| Method | Path                                                      | Purpose                              |
|--------|-----------------------------------------------------------|--------------------------------------|
| POST   | `/v1/spaces/:spaceId/query`                               | `Space.Query.Snapshot`               |
| POST   | `/v1/spaces/:spaceId/query/subscribe`                     | `Space.Query.Subscribe` (SSE)        |
| POST   | `/v1/spaces/:spaceId/aggregate`                           | `Space.Aggregate` (pipeline)         |
| POST   | `/v1/spaces/:spaceId/datasets/query`                      | `Space.QueryDataset.Snapshot`        |
| POST   | `/v1/spaces/:spaceId/datasets/query/subscribe`            | `Space.QueryDataset.Subscribe` (SSE) |
| POST   | `/v1/spaces/:spaceId/datasets/aggregate`                  | `Space.AggregateDataset` (pipeline)  |
| POST   | `/v1/spaces/:spaceId/modify`                              | `Space.Modify`                       |
| POST   | `/v1/spaces/:spaceId/upsert`                              | `Space.Upsert` (§ Upsert records)    |
| POST   | `/v1/spaces/:spaceId/delete-records`                      | `Space.Delete`                       |

Three query scopes:

- `POST /v1/spaces/:spaceId/objects/query` (+ `/subscribe`) —
  **cross-object**. Reads the per-space `objects` storage collection
  (one row per object: `any.type`, `any.collections` and its computed
  property values). Use this to find objects by
  property, e.g. `{"filter":{"<ownerId>.<propId>":"Casablanca"}}`, by
  type (`{"any.type": "<typeId>"}`) or by collection
  (`{"any.collections": "<collectionId>"}`).
- `POST /v1/spaces/:spaceId/query` (+ `/subscribe`) — **per-object**.
  Reads one of an object's own datasets (`objectId` and `dataset`
  required): a definition object's `properties`, `editor_blocks`,
  `chat_messages`, a runtime `<typeId>_<key>` storage collection, etc.
- `POST /v1/spaces/:spaceId/datasets/query` (+ `/subscribe`) — **a
  shared dataset across its objects** (`dataset` required, no
  `objectId`): every object's records of one runtime dataset declared
  `shared` (§ Shared datasets).

Every row in the per-space `objects` storage collection carries SDK-stamped
row-root fields alongside `id`, all derived/read-only (client writes
addressing them are rejected):

- `author` — identity that created the object (root-change signer);
- `createdAt` — object creation time (root-change time), an instant:
  `{"$date": "2026-08-05T17:00:00.000Z"}`;
- `spaceId`;
- `modifiedAt` — the instant of the latest synced change that touched
  the object, whatever dataset it landed on. Any property write bumps
  it; peers converge on the same value (LWW on the change's DAG
  order). It is the **author's clock** — sort/display quality, never a
  fencing token. Local- and account-scope writes (e.g. chat read
  flags) don't bump it.
- `modifiedBy` — the account identity that signed that same change:
  the object's last writer, `author` on an object nobody edited since
  it was created.

"Recently modified first" is `{"sort": ["-modifiedAt", "-id"]}`.

All six take POST (the filter/sort body doesn't fit a query string).
The bare `…/query` returns a point-in-time snapshot;
`…/query/subscribe` returns the same snapshot plus a live SSE stream of
windowed transitions. See `04-events.md` for the subscribe contract.

`modifiedAt` and `modifiedBy` are stamped from **one** change — the
object's latest by DAG order, whatever dataset it landed on (a
property write, an editor block, a chat message, a runtime-dataset
record, a record delete). They share that change's version, so they
move as a unit and never pair one change's time with another's
signer; a late arrival regresses neither, and concurrent writers are
resolved by DAG order, not by clock, so the winning identity may be
the one whose wall clock reads earlier — and `modifiedAt` can move
backwards. Deleting the object removes
the row outright, stamps included. `modifiedBy` is in the same
identity encoding as `author`, as chat `creator`, as `identity` in
`GET /v1/spaces/:spaceId/members` and as `id` from `GET /v1/account`:
clients resolve name and icon through the members list, falling back
to `GET /v1/identities/:identity` for a writer who has since left the
space. `modifiedAt` is indexed, `modifiedBy` is not — a filter on it
scans the storage collection. A missing `modifiedBy` means the row has not
been rebuilt yet or the latest change has no known signer, never
"nobody modified it".

A `filter` naming an operator outside the grammar is
`400 filter.unknown_operator`, with the offending token in
`details.operator` and the supported set spelled out in the message;
any other grammar violation is `400 filter.invalid` (`details.path`).
There is no `$contains` — a scalar already compares against array
elements, so `{"any.collections": "<collectionId>"}` is the contains
spelling (`any.type` is a scalar and compares directly). Filter
grammar and the array rules: `09-query.md`.

A per-object read (`objectId` in the body, and likewise the editor /
markdown / history routes) that names an object this space doesn't
have — never created here, or deleted — answers `404 object.not_found`.
The cross-object `objects/query` has no such failure mode: a filter on
a dead id just returns zero rows. Search hits can briefly outlive their
object (the index evicts asynchronously), so a client following a hit
into `/query` must treat 404 as "stale hit", not an error.

On an object the space has, `…/query`, `…/query/subscribe` and
`…/aggregate` answer `400 dataset.unknown` for a `dataset` the space
does not have: a mistyped name, or one whose declaring part is not on
this device — not arrived yet, or removed.
`GET /v1/spaces/:spaceId/datasets` lists a dataset once these reads
admit it. Records of a removed part stay readable on an object the
server still holds in memory. A dataset the space has reads as empty
on an object with no records of it. A subscribe on an object not on
this device yet opens an empty window, whatever the `dataset`. A
client following a search hit treats `dataset.unknown` as a stale hit.

#### Snapshot request body (shared by both `…/query` and `…/query/subscribe`)

```json
{
  "objectId":   "obj_abc",            // per-object variant only
  "dataset":    "notes",              // per-object variant only
  "filter":     { "tags": "idea" },
  "sort":       ["-_ver.id", "-id"],  // required when limit > 0 on subscribe
  "limit":      100,
  "offset":     0,
  "includeTotal":       true,         // populate `total` + `hasNext` in the snapshot
  "includeDeleted":     false,        // per-object `…/query` only — tombstones too, see below
  "mailboxCapacity":    256,          // subscribe only — default 256, min 16
  "driftBudgetPercent": 30,           // subscribe only — default 30
  "projection": { "any": 1, "<ownerId>": 1, "_ver": -1 }  // field paths → 1 include / -1 exclude
}
```

This field set is **closed**: an unrecognized top-level key answers
`400 request.unknown_field` listing the accepted vocabulary (so a
`filters` typo fails loudly instead of silently querying the whole
space), and a body that isn't a JSON object is `400 request.schema`.
An `objectId` that is a serialized nil (`"None"`, `"null"`,
`"undefined"`, …) is `400 object.id_required` — the caller's id
variable was unset. A subscribe with `limit > 0` and no `sort` is
`400 request.invalid_field` — a live window has to be ordered. The same
closed set guards the space-list, devices and files query/subscribe
bodies (plus their own `dataset` extra where documented).

**`projection`** shapes the records that come back — mongo's grammar,
a flat object of dotted field paths to `1` (include) or `-1`
(exclude). Omit it and records ship their full form. It applies to
snapshot frames AND to every `added` / `updated`
record in `changes` events, docs and per-field ops alike, so a
projected subscription cannot silently widen after the first update.
Full grammar, the `_ver` rule, and the divergences from mongo:
[`docs/09-query.md` § Projection](09-query.md).

**`includeDeleted`** (per-object `…/query` only) returns the dataset's
**record-level tombstones** next to the live rows: a deleted record
comes back as `{id, _deletedAt, _ver, _traces?}` with its content
wiped — `_deletedAt` is the discriminator, and a filter on a content
field never matches one. It exists for writers of `id: user` datasets:
a deleted id is burned forever (`upsert.record_deleted`), so the live
maximum is not the next free id — `{"includeDeleted": true, "sort":
["-id"], "limit": 1}` is the probe that finds the highest id ever
used. With it the snapshot reads through the SDK's find path rather
than the windowed live view (same filter / sort / limit / offset;
`total` is the full match count including tombstones). Refused on
`…/query/subscribe` (`400 request.invalid_field` — the live window
never carries tombstones) and an unknown field on `objects/query` (a
deleted object's row is purged, not tombstoned — § Object deletion).

Snapshot response (bare `…/query`):

```json
{ "records": [ /* *anyenc.Value rendered as JSON */ ],
  "total":   17,                      // omitted when includeTotal=false
  "hasNext": true }                   // more matches past this page; omitted when includeTotal=false
```

#### Modify records

`POST /v1/spaces/:spaceId/modify` → `Space.Modify`:

```json
{
  "objectId": "obj_abc",
  "dataset":  "notes",
  "records": [
    {
      "id":     "",
      "upsert": true,
      "ops": [
        { "type": "$set",       "path": "",     "value": { "title": "x" } },
        { "type": "$addToSet",  "path": "tags", "value": "idea" }
      ]
    }
  ],
  "traceIds": ["demo"]
}
```

`objectId` and `dataset` are required; each op is `{type, path?,
value?}` with `type` one of `$set` / `$unset` / `$inc` / `$addToSet` /
`$pull`, and an empty `path` on `$set` assigns every key of an object
`value`. A malformed body is `400 request.schema`. Response: `200` with
the shared write result (§ Write responses) — `recordIds[0]` is the
derived id for the empty-id upsert above. A dataset the object's type
does not declare is `400 dataset.not_declared`; a name that is not a
records dataset in the space is `400 dataset.unknown`.

A call is one change, checked whole before it enters the DAG: a record
the dataset's rules refuse (an id outside the pattern or over the
length, a required field missing from a create, a write-once field, a
value below the declared shape) fails the call with
`400 dataset.validation`, and nothing is written. `rejections` in a
`200` carries per-record and per-op refusals: a tombstoned id, a
strict update of an absent id, an author-only field written by another
author (§ Write responses). Screening a batch record by record is
`/upsert`'s job (§ Upsert records).

The body takes an optional **`scope`** selecting the write route:
`"synced"` (default — the object's own DAG change, synced to every
member) or `"local"` (device-only materialization: no DAG change,
never syncs, still flows through query/subscribe with a locally-minted
`versionId` and an empty `changeId`). A local write may only target
fields the dataset schema declares `local` (`x-scope` in
`GET …/datasets`) — e.g. chat's `unread` / `unreadMention` /
`unreadReactions` read-tracking flags on `chat_messages`. Constraints,
enforced with `400 request.schema`: explicit record `id`s, no
`upsert` (local fields annotate records the synced route created —
they never create records), no `traceIds`, and not the shared
`objects` dataset (local property values go through
`POST …/properties/:objectId/set/:ownerId`, which validates
per-property scope and kind). Ops that target a non-local field come back in
`rejections` (the write itself succeeds); the reverse direction — a
synced write touching a local field — fails whole with
`400 dataset.validation`. `"account"` is not writable here (account
scope covers property values only).

```json
{
  "objectId": "obj_abc",
  "dataset":  "chat_messages",
  "scope":    "local",
  "records": [
    { "id": "msg_1", "ops": [ { "type": "$set", "path": "unread", "value": true } ] }
  ]
}
```

`POST /v1/spaces/:spaceId/delete-records` → `Space.Delete`:
`{objectId, dataset?, recordIds, traceIds?}` (`objectId` and a
non-empty `recordIds` required — `400 request.missing_field`) →
`200` with the shared write result. Record tombstones are sticky: a
deleted id is never reused. A dataset declared `deleteBy: none` refuses
the call before anything is written: `409 dataset.undeletable`
(details.dataset, details.objectId), every record stays live.

#### Aggregate

The same three scopes take MongoDB-style aggregation pipelines — the
aggregation siblings of the query endpoints, snapshot-only (no
subscribe variant):

```
POST /v1/spaces/:spaceId/objects/aggregate     Space.AggregateObjects
POST /v1/spaces/:spaceId/aggregate             Space.Aggregate (objectId + dataset required)
POST /v1/spaces/:spaceId/datasets/aggregate    Space.AggregateDataset (dataset required, a shared dataset)
```

Body: `{objectId?, dataset?, pipeline: [...], groupLimit?,
accumArrayLimit?, memoryLimitBytes?, explain?}`. Response
`{records: [...]}` — pipeline result documents (a `$group` doc carries
the group key as `id`, never `_id`) — or `{plan: "..."}` with
`explain: true`. Tombstones are excluded server-side, same as `/query`.
Stage set, examples, limits, and the catalog of deliberate MongoDB
divergences live in [`docs/14-aggregation.md`](14-aggregation.md).
Errors: `aggregate.bad_pipeline` / `aggregate.limit_exceeded`
(`docs/06-errors.md`).

#### Subscribe (Server-Sent Events)

Three endpoints — POST, body as documented above:

```
POST /v1/spaces/:spaceId/objects/query/subscribe       (cross-object)
POST /v1/spaces/:spaceId/query/subscribe               (per-object)
POST /v1/spaces/:spaceId/datasets/query/subscribe      (a shared dataset across its objects)
```

Response is `Content-Type: text/event-stream`. Errors before the
stream opens use the canonical JSON envelope (`request.missing_field`,
`space.not_found`, ...). Once the response status is 200, problems
become SSE `event: closed` frames. The server holds the status back
for at most 2s while the SDK validates the request and the server
reads and encodes the snapshot; a slower open commits the 200 stream,
sends `: keepalive` comments until the snapshot is encoded, and
reports a failure after that point as `closed{open_failed}` with the envelope's `status`, `code`
and `message` (`04-events.md` § Contract, item 3).

Wire format:

```
event: ready
data: {}

event: snapshot
data: {"records":[{"id":"obj_a", "...": "..."}, ...], "total": 17, "hasNext": true}

event: changes
data: [{"versionId":"!!%>",
        "added":  [{"id":"obj_c","doc":{...},
                    "ops":[{"type":"$set","path":[],
                            "payload":{"title":"hello"}}]}],
        "updated":[{"id":"obj_a","doc":{...},
                    "ops":[{"type":"$set","path":["title"],
                            "payload":"renamed"}]}],
        "removed":[{"id":"obj_b","reason":"deleted"}]}]

: keepalive

event: closed
data: {"reason": "overflow"}
```

- **`ready`** — sent once when the subscription is registered. Wait
  for it before treating the stream as live.
- **`snapshot`** — sent once, right after `ready`. `records` is the
  materialised window (bounded by `limit`/`offset`); `total` is the
  unbounded filter-matching count and `hasNext` reports whether more
  matches exist past this page (`offset+len(records) < total`). Both
  are present only when `includeTotal` was set in the request body,
  and are counted in the snapshot's own read, so they describe exactly
  its rows; no later frame updates them.
- **`changes`** — JSON array of zero-or-more windowed events. Each
  event has `versionId` (per-change DAG order, locally-scoped — don't
  compare across peers) plus three buckets:
  - `added` — records that entered the visible window. Each carries
    the full `doc` plus the per-field `$set`/`$unset` ops that
    triggered the entry (a brand-new record's ops collapse to one
    multi-field `$set` at path `[]`).
  - `updated` — records already in the window whose state changed.
    Same `doc`+`ops` shape as `added`. Under a `projection`, `ops` can
    be absent — no op fell inside it; `doc` stays authoritative.
  - `removed` — `[{id, reason}]` for records that left the window.
    `reason` is `deleted` (the record is gone), `filtered-out` (an
    update made it stop matching the filter) or `displaced` (pushed
    past `limit`). Drop the id from the window in every case; only
    `deleted` means the record no longer exists.

  Each bucket is omitted when empty. An op's `path` is always a JSON
  array of segments — never `null`. An empty array `[]` means the
  record root: on `$set`, the payload is then an object whose top-level
  keys are themselves dot-separated paths to assign at. Only `$set` and
  `$unset` reach the wire (other operators arrive as their post-apply
  value). Events accumulated while a frame was being written coalesce
  into the next frame, so a slow client gets fewer, larger frames.

  An event with an empty `versionId` is the engine's re-read of the
  window from storage, or an object deletion. A window at `offset: 0`
  whose sort ends in `id` stays equal to a fresh query of the same
  body: what a change's own event could not say about the window, the
  re-read ships right after it — `added`, `updated` and `removed` alike, the first two with
  `doc` and no `ops`. A record without `ops`, in any event, is applied
  by taking `doc` whole.
- **`: keepalive`** — comment frame every 25s during silence; defeats
  idle middlebox timeouts.
- **`closed`** — terminal frame. Reasons:
  - `server_shutdown` — server got a signal or `POST /v1/shutdown`.
  - `deauthorized` — the account was torn down in place
    (`DELETE /v1/auth`, or a `replace` switch) while the server stays
    up; re-read `GET /v1/auth` before resubscribing. Also the end of a
    stream whose key was revoked or changed: `GET /v1/keys/me` tells
    which (`32-local-auth.md` § Keys).
  - `sdk_closed` — the SDK released the subscription channel (space
    or SDK closed).
  - `overflow` — the per-subscriber mailbox filled before the consumer
    drained it. The SDK closes the sub rather than dropping events —
    resubscribe to get a fresh snapshot.
  - `drifted` — the engine could not keep the window equal to storage.
    A window at `offset: 0` re-reads storage when rows leave it: a
    re-read that fails counts the rows it lost, and the stream closes
    once they reach `driftBudgetPercent` of `limit`, or at once when a
    row cannot be read and no re-read settles it, or when the re-read
    after a rebuild of the object's rows fails. A window that holds
    every match counts nothing. A window past an offset cannot
    re-read: every held row that is deleted or stops matching counts
    (a `displaced` row does not), and it also closes on a row it
    cannot read, and when a rebuild of an object's rows leaves it
    unable to confirm the rows it holds. Resubscribe.
  - `object_deleted` — per-object streams only (one object's dataset,
    one object's files): the object was deleted. Drop the view; a new
    POST for it is refused.
  - `open_failed` — the open failed after the stream was committed.
    `status`, `code` and `message` carry the error envelope; a 4xx
    refuses the request, a 5xx is retryable.

  Every reason but `object_deleted` and a 4xx `open_failed` means
  "the stream is over; for live state, open a new POST." Recovery is
  identical for `overflow`
  and `drifted` — the reason is split so clients can log and back off
  sensibly.

Subscriptions deliver events from registration onward only — there is
no replay. The bundled `snapshot` frame is the only point-in-time read.
There is no SSE `id:`; `versionId` orders events for fence-and-replay
across reconnects.

### Version history

| Method | Path                                                                                        | Purpose                       |
|--------|---------------------------------------------------------------------------------------------|-------------------------------|
| GET    | `/v1/spaces/:spaceId/objects/:objectId/history`                                             | `Space.History().ListChanges` |
| GET    | `/v1/spaces/:spaceId/objects/:objectId/history/diff`                                        | `Space.History().Diff`        |
| GET    | `/v1/spaces/:spaceId/objects/:objectId/history/:version`                                    | `Space.History().ViewAt`      |
| GET    | `/v1/spaces/:spaceId/objects/:objectId/history/:version/datasets/:dataset/records/:recordId`| `Space.History().RecordAt`    |

Read-only, per-object, and **snapshot-only** — there is no subscribe
variant. A **version is a ChangeId**: the content-hash CID of a DAG
change, which every write already returns as `changeId` in
[`ModifyResult`](#write-responses). It's stable across peers and
restarts, so a version handed out by one device resolves on another.
"State at version X" is the projection of exactly X's causal past —
not "the object at wall-clock time T". Concurrent branches mean two
peers can hold versions neither of which precedes the other; there is
no total order to page through, which is why listing is DAG order plus
a cursor rather than a timestamp range.

`timestamp` is the **author's clock**, Unix seconds — display-only.
Never sort or fence on it: it comes from whichever device wrote the
change, and nothing forces those clocks to agree.

`diff` is a static segment, never read as a `:version`.

**Excluded datasets.** `chat_messages` opts out of history
(`handler.Dataset.SkipHistory`; runtime datasets via `skipHistory`):
chat clients render live records only, so nothing reads a per-message
timeline. Writes to such a dataset are invisible to every history
endpoint, filtered or not; the DAG still retains them.

#### List changes

`GET …/history` pages an object's changes newest-first. Filters:
`dataset`, `recordId` (requires `dataset` → else `400
request.invalid_field`), `traceId`, `author`. Paging: `limit`
(default 50, capped at 200 — a larger value is clamped, not
rejected) + the opaque `cursor` echoed from the previous page. An
empty `cursor` in the response means history is exhausted.

`coalesce=true` groups consecutive same-author changes into one entry
whose `version` is the group's **newest** ChangeId and whose
`groupSize` is the member count (1 = ungrouped); `coalesceWindow`
bounds the gap in seconds (default 300, max 86400 — outside that →
`400 request.invalid_field`). Grouping follows the DAG: a linear
same-author chain coalesces, a branch does not.

```json
{
  "changes": [
    { "version":   "bafy…9c",
      "author":    "A5k…",
      "timestamp": 1763040000,
      "dataset":   "editor_blocks",
      "traceIds":  ["trace_…"],
      "touched":   [{ "dataset": "editor_blocks", "recordId": "blk_…", "ops": ["$set"] }],
      "groupSize": 3 }
  ],
  "cursor": "eyJ…"
}
```

A change's `truncated` field is **reserved and always false** — the SDK
keeps full local history. Errors across the history routes:
`404 object.not_found`, `404 history.version_not_found`,
`404 history.truncated`, `413 history.view_too_large`.

#### View at a version

`GET …/history/:version` materializes the object's live records at
that cut, grouped by dataset; records are raw dataset rows, the same
shape [`/query`](#data-plane) returns. Optional `dataset` narrows to
one. Empty datasets are omitted unless explicitly requested.

**Synced scope only.** Local and account-scoped values have no
history (they never entered the DAG) and are excluded — a history
view is not a substitute for a `/query` read.

`→ {version, datasets: [{dataset, records}]}`. The view is
request-scoped — there are no long-lived view handles over HTTP. A
version whose materialization exceeds the SDK's bound returns
`413 history.view_too_large` — narrow with `dataset`, or use the record
fast path.

#### One record at a version

`GET …/history/:version/datasets/:dataset/records/:recordId` is the
record-scope fast path: one record, no full-view materialization, so
it can't hit `view_too_large`. `→ {version, dataset, recordId, exists,
deleted?, record?}`. `exists: false` means the record wasn't
present at that cut; `deleted: true` means it was tombstoned and
`record` carries the tombstone row. For a record of a shared dataset
`:recordId` is the plain record id — the part of its `id` after
`<objectId>/` — or the `id` percent-encoded.

#### Diff

`GET …/history/diff` takes a required `version` and an optional
`base`. **Omit `base`** and you get the per-change *effect* diff —
`version` against its own DAG parents, i.e. "what did this change
do". Pass `base` and you get the cumulative `base..version` diff.
Scope with `dataset` and `recordIds` (comma-separated; requires
`dataset`).

```json
{
  "base":    "",
  "version": "bafy…9c",
  "datasets": [
    { "dataset": "editor_blocks",
      "records": [
        { "id":   "blk_…",
          "kind": "changed",
          "fields": [
            { "path": ["text"], "before": "old", "after": "new" }
          ] } ] } ]
}
```

`kind` is one of `added` / `removed` / `changed` / `deleted`. Field
diffs are leaf-level; an absent side is omitted (`added` has no
`before`). Peer-local bookkeeping (`_ver` and friends) never appears
— consistent with [`_ver` staying off the event stream](04-events.md).

### Types

| Method | Path                                                          | Purpose                |
|--------|---------------------------------------------------------------|------------------------|
| GET    | `/v1/spaces/:spaceId/types`                                   | `TypesAPI.List`        |
| POST   | `/v1/spaces/:spaceId/types`                                   | `TypesAPI.Create`      |
| GET    | `/v1/spaces/:spaceId/types/:typeId`                           | `TypesAPI.Get`         |
| PATCH  | `/v1/spaces/:spaceId/types/:typeId`                           | `TypesAPI.Patch` — name / description / icon / layout |
| DELETE | `/v1/spaces/:spaceId/types/:typeId`                           | `TypesAPI.Delete` — objects of the type keep its id |
| GET    | `/v1/spaces/:spaceId/types/:typeId/properties`                | `TypesAPI.Properties`  |
| POST   | `/v1/spaces/:spaceId/types/:typeId/properties`                | `TypesAPI.AddProperty` |
| DELETE | `/v1/spaces/:spaceId/types/:typeId/properties/:propId`        | `TypesAPI.RemoveProperty` |
| PATCH  | `/v1/spaces/:spaceId/types/:typeId/properties/:propId`        | `TypesAPI.PatchProperty` |
| GET    | `/v1/spaces/:spaceId/types/:typeId/parts`                     | `TypesAPI.Parts` — parts with their datasets |
| POST   | `/v1/spaces/:spaceId/types/:typeId/parts`                     | `TypesAPI.AddPart` — a part and its datasets, one change |
| PATCH  | `/v1/spaces/:spaceId/types/:typeId/parts/:partId`             | `TypesAPI.PatchPart`   |
| DELETE | `/v1/spaces/:spaceId/types/:typeId/parts/:partId`             | `TypesAPI.RemovePart` — the part and every dataset under it |
| POST   | `/v1/spaces/:spaceId/types/:typeId/parts/:partId/datasets`    | `TypesAPI.AddDataset`  |
| GET    | `/v1/spaces/:spaceId/types/:typeId/datasets`                  | `TypesAPI.Datasets` — the flat compiled view |
| PATCH  | `/v1/spaces/:spaceId/types/:typeId/datasets/:defId`           | `TypesAPI.PatchDataset` |
| DELETE | `/v1/spaces/:spaceId/types/:typeId/datasets/:defId`           | `TypesAPI.RemoveDataset` |
| POST   | `/v1/spaces/:spaceId/types/:typeId/datasets/:defId/fields`    | `TypesAPI.AddDatasetField` |
| PATCH  | `/v1/spaces/:spaceId/types/:typeId/datasets/:defId/fields/:fieldId` | `TypesAPI.PatchDatasetField` |
| DELETE | `/v1/spaces/:spaceId/types/:typeId/datasets/:defId/fields/:fieldId` | `TypesAPI.RemoveDatasetField` |
| POST   | `/v1/spaces/:spaceId/types/:typeId/datasets/:defId/indexes`   | `TypesAPI.AddDatasetIndex` |
| DELETE | `/v1/spaces/:spaceId/types/:typeId/datasets/:defId/indexes/:indexId` | `TypesAPI.RemoveDatasetIndex` |

`POST …/types` **requires** a non-empty **`xKey`** — the stable
programmatic handle a type is resolved by (the display `name` is not a
resolution key; a type without an xKey is reachable only by its CID).
The SDK treats xKey as non-unique display metadata, so the server
enforces it: empty → `400 type.xkey_required`; collision with an
existing type's or collection's `xKey` **or** id in the same space →
`409 type.xkey_conflict` (`details: {xKey, existingTypeId}`, or
`{xKey, existingCollectionId}` when a collection holds the handle — the
two surfaces share one namespace); a handle a usecase catalog bundle
declares → `409 type.xkey_conflict` (`details: {xKey, catalogBundleId,
usecase, spaceId}`) whether or not the usecase is set up, since holding it would
block that setup (docs/28-well-known-bundles.md § Handles). Clients derive
the xKey as a slug of the name (`"Pages"` → `pages`); it must survive
display-name renames. When the slug is taken — a handle of the space or
one the usecase catalog declares (`409 type.xkey_conflict`) — they
append a suffix until it is free (`task_2`, `task_3`). Create → `201 {"typeId": "…"}`. Built-in types (the hidden
`dataview` and `page`) are registered, not created here,
and resolve by their literal id; a registered type's parts are static —
`GET …/types/:typeId/parts` reads them compiled (keys as ids, a static
dataset's storage collection is its name, `module: records` on a schema-only
dataset), every write on them is `400 type.registered`, and a
registered type may be `hidden` like a user one. Documents and chats
are types with an editor or chat part (§ Documents and chats).

`GET …/types` returns the synthetic built-ins first — `any`,
`spaceIndex`, `type` (the meta-type: the shape of type objects
themselves: `xkey`, `layout`, `hidden`, `meta`) and `collection` (the
shape of collection objects) — then every
registered type, then the
space's user types. Built-ins and registered types report `builtIn:
true` with `xKey` equal to their id, which is what reserves those ids
against user definitions (`409 type.xkey_conflict`); user types omit
`builtIn` and carry their caller-set `xKey`. The four synthetic ids
are not settable on an object — a client offering "filter by type" or
"set the type" should skip them. Their properties (`GET
…/types/any/properties`, `…/types/type/properties`) come back with the
same `description` / `xFormat` slice a user definition carries —
`any.name` is `{"type": "text"}`, `any.createdAt` `{"type":
"datetime"}`, `type.hidden` `{"type": "checkbox"}`; identities, ids and
the icon carry a description alone (docs/27-descriptors.md).

Storage note for anyone reading raw rows (`GET …/properties/:objectId`,
`/query`): a type's own row keeps `any.name` / `any.description` /
`any.icon` where every object keeps them, but its xKey sits at
`type.xkey` — the meta-type's namespace, writable only on rows whose
`any.type` is the `__type__` marker (a collection object carries
`__collection__` there, and its handle at `collection.xkey`).
`TypeInfo.xKey` is the supported read; the raw path is for debugging.

The create body is `{name?, description?, iconCid?, xKey, layout?,
hidden?, meta?}` — **inline property definitions are not part
of type create** (no SDK surface accepts them). A `properties` key, or any
other unknown top-level key, answers `400 request.unknown_field`
pointing at the per-field route: create the type, then add each
property via `POST …/types/:typeId/properties` (each add materializes
the schema immediately) and each part via `POST …/types/:typeId/parts`.

`layout` is the type's rendering slice, stored on the meta-type
(`type.layout` on the raw row, next to `type.xkey`). An object has one
type — always: create requires one and it is never cleared — so its
layout is that type's. `layout` is a descriptor object in the
x-format shape — `{"type": "<slug>", "config": {…}}`, e.g.
`{"type": "page"}` or `{"type": "tabs"}` (v1 slugs `page`, `tabs`,
`chat`, `profile`; an open set, the client's vocabulary). The server
checks only the shape: `type` a non-empty slug, `config` an object
(`400 request.invalid_field`). **`PATCH …/types/:typeId`** takes
`{name?, description?, iconCid?, layout?, hidden?, meta?}`,
at least one (`400 request.missing_field`): absent keeps, an empty
string clears a text field, `"layout": null` clears the layout; `204`,
`400 type.registered` on a built-in, `404 type.not_found`,
`410 object.deleted`.

`hidden` (bool, `type.hidden`) keeps the type out of `GET …/types` —
the picker view — unless the request carries `?includeHidden=true`;
`GET …/types/:typeId` resolves a hidden type always, so an object of
that type still renders. A bundle root is hidden when its install
asks for it (`hidden` in § Bundles): a root that only hosts its
bundle's records should be, since setting it on another object would
grant that object the bundle's storage collections; a root that is a
type objects have stays listed.

`meta` (`type.meta`) is the open bag of consumer flags on a type — one
string, bool or number per single-level key (no `.`, no `$`, ≤64
bytes; `400 request.invalid_field` otherwise), opaque to the server.
Create takes it whole, values only (`null` is refused); PATCH patches it **per key** — a scalar sets
the key, `null` unsets it, keys not named are untouched — so two
devices writing different keys merge instead of clobbering each
other. Consumers read the keys they own; the server interprets none
of them.

`GET …/types/:typeId` and `GET …/types/:typeId/properties` answer `404
type.not_found` for an unknown typeId (never existed, or an id that
resolves to a non-definition object), `410 object.deleted` for a deleted
one, and `400 type.not_a_type`
when the id names a user collection (§ Collections; a registered
collection has no type row either, so `miniapp` / `bin` / `template`
answer `404`),
so a `200 []`
properties list always means "the type exists and has no property
definitions yet".

`DELETE …/types/:typeId` deletes a user type → `204`. Its objects are
not touched: each keeps the id in `any.type` and its values under the
type's namespace, and `{"any.type": "<typeId>"}` still returns them.
Its parts go with it, so, as after a retype, its datasets' records stay
but take no more writes (`400 dataset.not_declared`). A bundle root is
uninstalled with `DELETE …/bundles/:bundleId` (§ Bundles). A
built-in or registered type is `400 type.registered`, a user collection
id `400 type.not_a_type`, an already-deleted id `410 object.deleted`,
any other id — unknown or a registered collection's —
`404 type.not_found`; a reader or guest is
`403 space.read_only` and a derived root `409 object.derived_undeletable`,
as on object deletion (§ Object deletion).

**Property definitions are one surface.** Everything from here to the
end of this subsection holds verbatim for a collection's columns:
`GET/POST …/collections/:collectionId/properties` and
`PATCH/DELETE …/collections/:collectionId/properties/:propId` take the
same bodies and answer the same codes (§ Collections).

`POST …/properties` — the definition → `201 {"propId": "…"}`. `kind`
(`string` / `number` / `boolean` / `null` / `array` / `object` /
`datetime`) is
**required** and pinned — missing or unknown is `400 request.schema`;
nothing is defaulted from the descriptor. Body:

```json
{ "name": "Stage", "xKey": "stage", "kind": "array",
  "meta": { "index": "basic" },
  "xFormat": { "type": "choice", "pos": "a0",
               "config": { "multiple": false },
               "options": { "lead": { "name": "Lead", "color": "grey", "pos": "a0" } } } }
```

- **`xKey`** — the property's handle: an alias, not a storage key
  (values live under the content-addressed `propId`; keying a write by
  xKey is `property.not_found`). Unique **within the owning type or
  collection** — a
  read-then-create preflight, `409 property.xkey_conflict`
  (`details: {xKey, existingPropId}`); two devices working apart can
  still both land it, and then both columns persist (docs/27-descriptors.md
  § Handles). Mutable via PATCH, same check.
- **`meta`** — the consumer flags the server interprets: only
  **`meta.index`**, which controls how the search indexer treats the
  property's value (absent ⇒ indexed under the default scope `props`;
  `"<scope>"` ⇒ that scope; `"none"` ⇒ excluded — `docs/13-index.md`
  § prop chunker). Any other key → `400 request.invalid_field`;
  descriptive metadata (display order, icon, …) lives under `xFormat`.
- **`xFormat`** — the descriptor: everything descriptive beyond the
  kind, one object the SDK stores opaquely and **this server is the
  semantics boundary for**. The full contract — the seven interpreted
  keys (`type`, `icon`, `pos`, `options`, `relation`, `config`,
  `links`), the v1 slug
  vocabulary and the kind each requires, the merge model, the client
  rules — is `docs/27-descriptors.md`. On create the interpreted keys are
  typed, the slug is checked against `kind`, `tags` / `validate` /
  `compute` are refused, vendor-namespaced keys (`acme`) pass verbatim,
  and every key in the bag is non-empty, dot-free and not `$`-prefixed:
  `400 request.invalid_field` for a shape problem, `400
  property.format_invalid` for a vocabulary one. `null` reads as absent.
- **`scope`** — the property's write/sync class: `"synced"` (default —
  everyone in the space), `"account"` (this account's devices only, via
  the private tech space), or `"local"` (this device only, never synced).
  `"derived"` is reserved for built-ins → `400 request.schema`. Like
  `kind`, scope is pinned by the first write — changing it means defining
  a new property. `GET …/properties` returns each definition's `scope`
  (a definition without one reads back as `"synced"`). Value writes
  need no scope parameter: `/set/:ownerId` auto-routes by the declared
  scope (§ Properties).

```json
{ "name": "pin", "kind": "boolean", "xKey": "pin", "scope": "local" }
```

`GET …/properties` reads every definition back as
`{id, name?, description?, xKey?, kind, scope, meta?, xFormat?}` —
`xFormat` verbatim as stored, absent for a property that never declared
one (it renders structurally from `kind`).

**Values are validated against the current slug** on every property
write — `POST …/set/:ownerId`, `initialProperties` on object create,
bundle `rootProperties`: a `date` is an instant at midnight UTC, a
`relation` an array of plain `any://<objectId>` URIs (no spaceId
segment, no fragment), a `member` an array of `any://u/<identity>` URIs
(a base58 identity, no params, no fragment), a `choice` an array of
option keys (one unless `config.multiple`), a `period` / `money` / `geo`
its exact shape, and so on per the vocabulary table →
`400 property.format_violation` (`details: {propId, format, reason}`;
`format` is the slug). Option membership is **not** enforced
(dangling-tolerant), nor is object existence or type, nor roster
membership. An unknown slug gets no value checks. A raw
`POST /v1/spaces/:spaceId/modify` against the `objects` dataset is not
checked against the descriptor.

**`PATCH …/properties/:propId`** — a generic per-path patch to a property
definition (`TypesAPI.PatchProperty`): rename, the handle, the index
flag, and every descriptor path — slug, icon, order, option CRUD,
relation targets, config. Body:

```json
{ "set":   { "xFormat.options.high.name": "High",
             "xFormat.options.high.color": "red",
             "xFormat.options.high.pos": "a0",
             "xFormat.config.multiple": true },
  "unset": [ "xFormat.options.low" ] }
```

`set` maps a dotted path to its new value; `unset` lists dotted paths to
remove (naming a whole option key, e.g. `xFormat.options.high`, deletes
that option). All ops apply in one CRDT change (atomic); each leaf
merges per-path, so concurrent edits to different options/leaves
converge. Deleting then re-adding the same option key works (it's a
field unset, not a record tombstone); unsetting the last option leaves
an empty `options` object behind.

Mutable paths: `name`, `description`, `xKey`, `meta.index`, and every
path under `xFormat`. **A `set` targets a leaf and never carries an
object**: `xFormat` itself, `xFormat.options`, `xFormat.options.<key>`,
`xFormat.options.<key>.meta`, `xFormat.relation`, `xFormat.config` and
`meta` can be **`unset`** but not set (a set would replace the whole
container and drop what other clients wrote) → `400
request.invalid_field`. Interpreted leaves are typed —
`type` / `icon` / `pos` / `links` / option `name` / `color` / `pos` /
`meta.<k>` strings, `relation.targetTypes` an array of strings, `relation.filter`
a string that parses as a query condition, `config.<k>` a scalar —
`400 request.invalid_field` on a wrong shape, `400
property.format_invalid` on an unparseable filter, a set of a reserved
key (`validate`, `compute` — unset stays allowed as the repair path), or
a `xFormat.type` that does not fit the pinned kind (a slug only moves
within one kind). Vendor subtrees take any non-object value at any
depth, with the same key rules as create. Outside `xFormat` a set value
is a JSON string — `null` is refused, a clear is an unset. Pinned paths
(`kind`, `scope`, `items`, `properties`, `key`, `id`) → `400
property.immutable`; unknown paths → `400 request.invalid_field`; a
`xKey` another property holds → `409 property.xkey_conflict`.
POST/PATCH/DELETE of a property on a registered built-in definition,
type or collection → `400 type.registered`.
Returns `204`; `404 sdk.not_found` for an unknown type/propId. At least
one `set`/`unset` entry is required (`400 request.missing_field`).

Examples: rename `{ "set": { "name": "Priority" } }`; recolor
`{ "set": { "xFormat.options.high.color": "blue" } }`; delete an option
`{ "unset": [ "xFormat.options.high" ] }`; grow a descriptor onto a bare
property `{ "set": { "xFormat.type": "email", "xFormat.icon": "envelope" } }`.

**`DELETE …/properties/:propId`** (`TypesAPI.RemoveProperty`) tombstones
the definition and returns `204`. Existing instance values are **not**
cleaned up — subsequent writes to that propId are dropped op-by-op
(dangling-tolerant). Unknown/already-removed propId → `404 sdk.not_found`.

#### Parts and modules

A type is properties (the columns on its objects) plus **parts**: the
display units a client renders for an object of the type — a body, a
transcript, a task list — each owning one or more **datasets**. Every
dataset is served by a **module**: `records`, the built-in generic
module (a schema-enforced dataset, § Runtime dataset schemas below),
or a compiled-in module with its own handler and write surface —
`editor` (block bodies, § Objects) and `chat` (messages, § Chat). The
part is what the client renders; the module is what the server
enforces.

Where a dataset's records live is its **storage collection** — the
`dataset` value on every read and write. The dataset's `key` decides
it:

- **canonical**: a module dataset with no `key`, or with the module's
  canonical name as its key — `editor_blocks`, `chat_messages`. Every
  type declaring it addresses the same storage collection, so an
  object that takes another document type keeps the body it already
  has. A type declares it at most once (a second is `409
  dataset.key_conflict`). `chat` admits no other key.
- **namespaced**: any other key — `<typeId>_<key>`. Owned by this type
  alone; two types each declaring an editor dataset keyed `notes` have
  two bodies. `records` has no canonical storage collection, so a
  records dataset always names a key: without one it is `400
  request.missing_field` on the dataset route, `400
  dataset.decl_invalid` in a part draft and `400 request.invalid_field`
  in a bundle body.

A dataset is canonical when its `collection` — `name` on `GET
…/datasets` — is its module's canonical name.

A module may be **reserved** to the server's own installs: a part or
dataset draft naming it — on a type, or in a bundle body — is `400
dataset.module_reserved`, decided from the compiled-in catalog before
any wait. Only the server's own catalog install and a registered
type's static part may declare it, and the install root is the
module's **only carrier** — the root hosts its own declaration, and
setting that type on any other object (create `type`,
`POST …/properties/:objectId/type/:typeId`, an `any.type` op through
`…/modify`) is `400 type.reserved_carrier` (the SDK's local write
pre-flight; the create path is refused before the tree is minted). A
registered type's static declaration is not a carrier. No shipped
module is reserved: any type may declare `editor` and `chat`.

**An object holds a storage collection while its type declares it.**
The write gate is on the object's `any.type`: a write into a storage
collection the object's type does not declare — the SDK's local
write-time check, on every module's write path — is `400
dataset.not_declared`. Set the type first (object create `type`,
`POST …/properties/:objectId/type/:typeId`); no write sets one. A type
definition object holds its own datasets with no membership at all — a
definition implements itself.
Inbound changes are read-tolerant, so a peer that removed a part still
applies data from before the removal. Removing a part withdraws the
declaration: the storage collection stops accepting writes on objects
of that type; existing records are not cleaned up.

`POST …/types/:typeId/parts` → `201 {partId}` — the part and every
dataset under it land in one change:

```json
{ "key": "body", "name": "Description", "pos": "a0",
  "ui": { "type": "document" },
  "datasets": [ { "module": "editor" } ] }
```

```json
{ "key": "transcript", "name": "Transcript", "ui": { "type": "table" },
  "uses": ["speakers"],
  "datasets": [ { "key": "segments", "idRule": "user",
      "fields": [ { "key": "time", "kind": "number" },
                  { "key": "speaker", "kind": "string" },
                  { "key": "text", "kind": "string", "mutableBy": "any" } ] } ] }
```

- `key` — a slug (`[a-z][a-z0-9_]*`, ≤64), unique among the type's
  parts, pinned (`409 dataset.key_conflict`; `400 dataset.decl_invalid`
  for a non-slug).
- `name` / `icon` / `pos` / `hidden` — the display slice; clients sort
  parts by `pos` (lexid) and hide `hidden` ones by default.
- `ui` — the widget descriptor, an object in the x-format shape
  (`{type, config}`) with a client-owned vocabulary (v1: `document`,
  `chat`, `table`, `list`, `board`, `gallery`, `chart`, `properties`;
  an open set — an unknown slug renders the module default); replaced
  whole; absent = the first dataset's module default.
- `uses` — keys of other datasets **of this type** the part renders
  without owning (a transcript part reading the `speakers` dataset).
- `datasets` — the initial declarations, each `{key?, module?, …}`
  plus the records-module schema fields below. `module` defaults to
  `records`; an unknown module is `400 dataset.module_unknown`. A
  module-served dataset (`editor`, `chat`) carries **no** `fields` and
  no `deleteBy` — the module owns the schema and the delete rule — so
  either on it is `409 dataset.module_owned`.

`GET …/types/:typeId/parts` → `{parts: [{id, key, name?, icon?, pos?,
hidden?, ui?, uses?, datasets: [<DatasetDef>…]}]}` — the compiled
view, each dataset carrying its `collection`, `module` and
`partId` (the same `DatasetDef` shape `GET …/datasets` lists flat).
Parts and datasets fold by key across replicas (two devices declaring
the same key while apart converge on one definition; a disagreement on
a pinned leaf marks it `invalid`).

**`PATCH …/parts/:partId`** takes `{set, unset}` over the mutable
leaves `name`, `icon`, `pos` (strings), `hidden` (boolean), `ui` (an
object, replaced whole), `uses` (an array of keys); `key` is pinned
(`400 dataset.immutable`). **`DELETE …/parts/:partId`** removes the
part and every dataset under it (`204`; `404 sdk.not_found`). Datasets
are added later with `POST …/parts/:partId/datasets` → `201
{datasetDefId, collection}` and evolve through the dataset routes.
Every write on a registered built-in type is `400 type.registered`.

Rendering rule for clients: render the object's one type — its
`layout` with that type's parts, ordered by `pos`. The property groups
come from the type **and** every collection the object is filed under
(§ Collections).

#### Runtime dataset schemas

A declarative dataset schema, defined at runtime under a part of a
**user type**, enforced generically by the SDK apply path on every
peer as the definition syncs: required fields, write-once vs
author-mutable fields, author-only delete, derived creator/time
stamps, user-supplied record ids, search extraction. This is the
`records` module — the default when a dataset names none. Registered
built-in types (`dataview`, `page`, …) refuse (`400 type.registered`) —
their datasets are statically declared. SDK contract (vocabulary,
convergence rules, storage model, runtime registration): the SDK's
[`docs/17-user-datasets.md`](https://github.com/anyproto/any-sync-sdk/blob/main/docs/17-user-datasets.md).

`POST …/types/:typeId/parts/:partId/datasets` → `201 {datasetDefId,
collection}` (or inline in the part's `datasets` on `POST …/parts`):

```json
{ "key": "articles", "displayName": "Articles",
  "idRule": "user", "deleteBy": "author",
  "search": { "title": "title", "text": "body" },
  "fields": [
    { "key": "title", "kind": "string", "required": true, "mutableBy": "author",
      "description": "Headline", "xFormat": { "type": "text", "icon": "heading" } },
    { "key": "body",  "kind": "string", "mutableBy": "author" },
    { "key": "author",    "stamp": "creator" },
    { "key": "createdAt", "stamp": "createTime" },
    { "key": "updatedAt", "stamp": "modifyTime" } ] }
```

- `key` — the dataset's slug inside the type; pinned, unique among the
  type's parts and datasets (`409 dataset.key_conflict`). The records
  live in the namespaced storage collection **`<typeId>_<key>`** — the
  `collection` the reply and every listing carry, and the `dataset`
  value on reads and writes. Keys are never space-unique: two types
  can each declare `entries`, and the search indexer's virtual names
  cannot collide with a namespaced storage collection. Definitions racing in
  from other members fold by key SDK-side (smallest definition id
  wins; a pinned-leaf disagreement marks the fold `invalid`).
- `idRule` — `auto` (default; record ids derived from the change,
  explicit client ids rejected) or `user` (caller-supplied ids under
  `idPattern` / `idMaxLen`, defaults `[A-Za-z0-9._:-]+` / 128; the id
  doubles as the upsert idempotency key).
- `deleteBy` — `anyone` (default), `author` (requires a
  `stamp: creator` field; deletes by anyone else are dropped at apply)
  or `none` (no record delete at all: `delete-records` answers
  `409 dataset.undeletable` and writes nothing, a delete arriving from
  another device is dropped at apply, so an id is never burned; object
  deletion still purges). `none` needs no stamp, so with `idRule: user`
  and `mutableBy: any` fields it is the shape that converges under
  concurrent same-id creates, by different members or by two devices
  of one account.
- per-field `mutableBy` — `never` (default, write-once: writable only
  in the creating change); `author` (requires a `stamp: creator` field)
  or `any` opt into post-create edits. Every allowed edit bumps the
  `modifyTime` stamp if declared.
- per-field `stamp` — `creator` / `createTime` / `modifyTime`: derived
  at apply time, client writes rejected; forces derived scope; `kind`
  may be omitted (creator ⇒ string, times ⇒ datetime).
- `required` — must be present on create; declarable only at
  AddDataset (an additive required field would reject the dataset's own
  history on fresh devices) and incompatible with `stamp`.
- `search` — the x-search extraction mapping (docs/13-index.md
  § Schema chunker); `title`/`text` either optional. `text` is a bare
  field key **or a non-empty array of field keys** (`["body",
  "notes"]`) — the indexer renders each mapped field and joins the
  non-empty values into one body, in mapping order. A single key is
  canonicalized to the bare string on every read-back (definition list
  and discovery), so single-field declarations keep the scalar shape.
  An array must name at least one key, none empty, no duplicates
  (`400 dataset.decl_invalid`). Mapped keys are not required to be
  declared fields (dynamic datasets may map undeclared ones). The
  optional `scope` slug (`index.ValidScope`; `400
  request.invalid_field` otherwise) picks the index scope the
  dataset's entries land under — absent = `basic`. Scopes are the open
  slug set `/search` filters on; `props` inherits that scope's
  FTS-only rule (never embedded).
- `dynamic` (free-form keys next to the declared fields; a `records`
  dataset declares at least one field or sets `dynamic: true`) /
  `skipHistory` (out of version history; applies from the next time
  the object's history index opens) / per-field `scope` (`synced`
  default or `local`) and `shape` (`{kind, items?, properties?}`).
- `shared` — every object's records in one storage collection per
  space, readable across objects (§ Shared datasets).
- `indexes` — declared secondary indexes, `[{key, fields, sparse?}]`
  (§ Declared indexes).
- per-field `description` and **`xFormat`** — the descriptive slice: the
  same descriptor a property carries (`docs/27-descriptors.md`),
  validated the same way against the field's kind (the wire `kind`, the
  shape's top-level kind, or the kind a stamp implies — creator ⇒
  string, times ⇒ datetime) and stored opaquely. Neither enters the
  schema — a display edit never re-registers the dataset.

`GET …/datasets` reads each field back whole: `{id, key, name?,
description?, kind, shape?, scope, required?, mutableBy, stamp?,
xFormat?}` — `shape` (`{kind, items?, properties?}`) only when one was
declared beyond the bare kind. Space-level discovery
(`GET /v1/spaces/:id/datasets`) renders `description` and `x-format` on
the field nodes of the JSON Schema document.

**`PATCH …/datasets/:defId/fields/:fieldId`** (`TypesAPI.PatchDatasetField`)
edits one field's mutable leaves under the property PATCH rules: `name`,
`description` (strings), and every path under `xFormat` (a `set` targets
a leaf, containers are unset-only, interpreted leaves are typed, a slug
move is checked against the field's kind). The behavioral declaration —
`key`, `kind`, `shape`, `scope`, `required`, `mutableBy`, `stamp` — is
pinned → `400 dataset.immutable`. `404 sdk.not_found` when the field is
not on this dataset. Returns `204`.

A malformed declaration (unknown enum labels, a non-dynamic `records`
dataset with no `fields`, `mutableBy: author` without a creator stamp,
duplicate stamp kinds, …) → `400 request.invalid_field` or `400
dataset.decl_invalid`.

**Semantics of the pinning model:** behavioral parts — `key` (and with
it the storage collection name), `module`, `dynamic`,
`idRule`/`idPattern`/`idMaxLen`, `deleteBy`, `skipHistory`, `shared`,
field `key`/`kind`/`shape`/`scope`/`required`/`mutableBy`/`stamp`, and
every part of an index — are
pinned for the definition's life; remove and re-add under a new
definition to change them. Display parts patch:
**`PATCH …/datasets/:defId`** takes the same `{set, unset}` shape as
property patch over the mutable leaves `description`, `displayName`,
`search.title`, `search.text`, `search.scope` (a whole `search`
replace is pinned; a scope value must pass `index.ValidScope`). Every
leaf is a plain string except `search.text`, which also accepts a
non-empty array of unique field keys — same forms and validation as
the declaration (`400 request.invalid_field` on an invalid array; a
single-element array is stored as the bare string). A search-mapping
patch applies to records as they (re-)index — already-indexed docs
keep their stored scope and extracted text until their object next
goes dirty.
Pinned path → `400 dataset.immutable`; unknown
`defId` → `404 sdk.not_found` (existence-preflighted — the SDK itself
would silently no-op).

**Evolution is additive**: `POST …/datasets/:defId/fields` → `201
{fieldDefId}` appends a field (never `required`);
`DELETE …/datasets/:defId/fields/:fieldId` drops one field definition
(values stay stored; subsequent writes to the field are rejected as
undeclared on non-dynamic datasets; a removal that would invalidate
the remaining declaration — e.g. the creator stamp of an author-gated
dataset, or the last field of a non-dynamic dataset — is refused, and
so is the removal of a field a declared index names: `400
dataset.decl_invalid`, remove the index first). The SDK keys field definitions by (typeId,
fieldId) — `:defId` rides the URI for hierarchy only.

`GET …/types/:typeId/datasets` returns the compiled view:
`{datasets: [{id, key, collection, module, partId,
displayName?, description?, dynamic?, idRule, idPattern?, idMaxLen?,
deleteBy, skipHistory?, shared?, search?, fields: [<field>…],
indexes?: [{id, key, fields, sparse?, invalid?, invalidReason?}],
invalid?, invalidReason?}]}` with each field read back whole as above.
`invalid` marks a definition whose folded declaration fails validation
— it never registers or accepts data but stays listed so it can be
repaired (add the missing field) or removed. Runtime datasets also
appear in the space's discovery document (§ Dataset schema discovery)
under their collection name with `owners`, `module` and the behavioral
`x-*` keywords.

`DELETE …/datasets/:defId` tombstones the definition (unknown defId →
`404 sdk.not_found`, existence-preflighted). Existing record data is
**not** cleaned up (the property-removal stance); subsequent writes
drop once peers apply the removal; the search index evicts the
collection's docs lazily (docs/13-index.md § Removal semantics).

**Data path:** the existing dataset-parameterized surface works as-is —
`POST /v1/spaces/:spaceId/modify` / `/delete-records` write,
`POST …/query[/subscribe]` read (dataset = the definition's storage
`collection`; records live on objects whose type owns the dataset, and
on the declaring type object itself — the first write needs that type
set, e.g. via object create `type`; `400 dataset.not_declared`
otherwise). `id: user` datasets additionally get the batch upsert
below.

#### Shared datasets

A `records` dataset declared `"shared": true` keeps the records of
every object of its type in one storage collection per space. A record
still belongs to the object it is written on; what changes is that the
dataset can be read across objects. `shared` is pinned, and a module
dataset refuses it (`400 dataset.decl_invalid`; `400
request.invalid_field` in a bundle body).

- **Record ids.** Every read returns a record with
  `id: "<objectId>/<recordId>"` and `_objectId: "<objectId>"`. The
  record id itself — auto-derived or caller-supplied — never holds a
  `/`.
- **Writes** go through the per-object routes (`modify`,
  `delete-records`, `upsert`) and take the plain record id, or the
  `id` of a record of the request's own `objectId`. A record id of
  another object is `400 record.wrong_object` on `modify` and
  `delete-records`, and a per-record `upsert.rejected` on `upsert`.
  `modify` and `upsert` return `recordIds` in the
  `<objectId>/<recordId>` form.
- **One object** is read through `POST …/query[/subscribe]` and
  `POST …/aggregate` with `objectId` + `dataset`, as any dataset.
- **Every object** is read through the dataset scope:

```
POST /v1/spaces/:spaceId/datasets/query             { dataset, filter?, sort?, limit?, offset?, includeTotal?, projection? }
POST /v1/spaces/:spaceId/datasets/query/subscribe   same body; SSE
POST /v1/spaces/:spaceId/datasets/aggregate         { dataset, pipeline, groupLimit?, accumArrayLimit?, memoryLimitBytes?, explain? }
```

  `dataset` is the storage collection (`<typeId>_<key>`, the
  definition's `collection`). The reply shapes and the SSE frames are
  the per-object ones. The read covers the records this device has
  synced; no object is opened for it.
- **Live.** A dataset-scope subscription carries the changes of every
  object's records. Deleting an object arrives as `removed` entries
  for the records it held, in batches with an empty `versionId`.
- **Filters on `id`** compare the whole `<objectId>/<recordId>`
  value, in both scopes: one object's record ids from `a` up to `b`
  are `{"id": {"$gte": "<objectId>/a", "$lt": "<objectId>/b"}}`.
- **Order.** `_ver` orders the changes of one object. Records of
  different objects share no version order: sort on a declared field,
  then `id`.
- **Errors.** `400 dataset.not_shared` — the dataset is not shared, or
  the space does not hold it. `400 request.unknown_field` — a key the
  body does not take, `objectId` included. `405 space.unsupported` on
  the tech space.
- **Links and search.** In an `any://` record link, a search hit and a
  link source, `recordId` is the plain record id next to its
  `objectId`.

#### Declared indexes

A `records` dataset declares secondary indexes: in the draft's
`indexes`, or later — also on a dataset that holds records:

```
POST   /v1/spaces/:spaceId/types/:typeId/datasets/:defId/indexes            { key, fields, sparse? }  → 201 { indexDefId }
DELETE /v1/spaces/:spaceId/types/:typeId/datasets/:defId/indexes/:indexId   → 204
```

```json
{ "key": "by_start", "fields": ["start", "_objectId"] }
```

- `key` — the index's slug, unique within the dataset.
- `fields` — one to four paths in order; a `-` prefix keeps a path
  descending. Each names a declared field of kind `string`, `number`,
  `boolean` or `datetime`, or `_ver.id` (creation order within one
  object); a shared dataset also takes `_objectId`. An indexed field's
  key is letters, digits and `_`, starts with a letter and is at most
  48 bytes. A filter or sort on a leading run of the fields is a range
  read (`09-query.md` § Indexes & cost).
- `sparse` — leaves a record out of the index unless it carries every
  indexed field.
- At most eight indexes per dataset. No unique index.
- Every part is pinned: replace an index by removing it and adding
  another.
- A malformed or unsatisfiable draft — unknown field, a field of
  another kind, a taken key, a ninth index — is
  `400 dataset.decl_invalid`; a module dataset is
  `409 dataset.module_owned`; an unknown `defId` on POST, or an
  unknown `indexId`, is `404 sdk.not_found`. On DELETE the index is
  found by `indexId` within the type — `:defId` rides the URI for
  hierarchy only.

Definitions sync, so every device holds the same set, and each device
builds its own indexes:

- **A shared dataset** is indexed once per space, in the background,
  when the definition reaches the device. The build reads the whole
  collection, and **every write to the account's data waits until it
  ends**.
  It shows in the process view as `dataset.index.<spaceId>`
  (`22-processes.md`). Queries scan until it ends.
- **A per-object dataset** indexes each object's records the next time
  that object's dataset is read or written.

`GET …/types/:typeId/datasets` lists every definition, an `invalid`
one included. Two devices editing one dataset at the same time can
leave an index that names a field the other removed, or a ninth index:
such a definition is built nowhere, carries `invalidReason`, and stays
listed until removed. `GET …/datasets` (discovery) lists the valid
ones.

#### Upsert records

`POST /v1/spaces/:spaceId/upsert` (`Space.Upsert`) — schema-driven
batch ingest into an `id: user` dataset:

```json
{ "objectId": "bafy…", "dataset": "articles",
  "records": [
    { "id": "a1", "fields": { "title": "Hello", "body": "…" } } ],
  "pageSize": 500, "traceIds": ["import-42"] }
```

Per record, keyed by the caller-supplied id (the idempotency key):
absent → created (one multi-field set); present → mutable fields
(declared mutable, or undeclared on a `dynamic` dataset) are diffed
against stored values, each changed field lands as a
single-path set, identical records are skipped. Re-running an identical
batch is a no-op. One CRDT change per page (`pageSize` default 500). Not
transactional against concurrent writers. Concurrent creates of one id,
by different members or by two devices of one account that have not
synced, converge unless the dataset declares write-once fields (a field
without `mutableBy` is one), stamps or author gates. A write-once field
then keeps, on each device, the value of the create that device applied
first, and nothing reports it; such a dataset keeps one writer per id.
A create that fails a required
field or a value shape is screened whole only when it applies first,
so writers keep the local pre-flight (the SDK's
[`docs/user-datasets.md` § The IdRule: user contract](https://github.com/anyproto/any-sync-sdk/blob/main/docs/user-datasets.md#the-idrule-user-contract)).

Response (200 even with rejections — the `/modify` partial-success
stance):

```json
{ "pages": [ { "versionId": "…", "changeId": "…", "recordIds": [] } ],
  "created": 1, "updated": 0, "skipped": 0,
  "rejections": [ { "index": 3, "id": "a4",
                    "code": "upsert.immutable_field",
                    "reason": "…" } ] }
```

Rejection codes: `upsert.immutable_field` (payload would change a
write-once field), `upsert.not_author` (author-mutable field on another
author's record), `upsert.record_deleted` (stored tombstone — ids never
reuse), `upsert.rejected` (creation screening: missing required field,
id pattern/length violation, undeclared field on a non-dynamic dataset,
write to a stamped field, on a shared dataset the id of another
object's record — the specific cause in `reason`). Whole-call
errors: `400 request.missing_field` (no `objectId`, `dataset` or
`records`), `400 upsert.requires_user_ids` (dataset not declared
`idRule: user`), `400 dataset.unknown` (no such records storage
collection in the space — a module's storage collection such as
`chat_messages` is never upsertable), `400 dataset.not_declared` (the
object's type does not declare it).

#### Documents and chats

There is no built-in `editor` or `chat` type. "This object is a
document" is a type whose part declares the editor module — the built-in
`page` (§ Built-in hidden type: `page`) or a user type; a client's own
document type is registered as a bundle-declared type with an editor
part (§ Bundles), so every device converges on one type per space
instead of minting parallel ones. "This object is a chat" is likewise
a type whose part declares the chat module — the catalog's general chat
installs the space-wide one (§ Chat). Listing a space's documents is
a filter on the type ids that declare the editor (`owners` of
`editor_blocks` in § Dataset schema discovery — `page` is always among
them): `{"filter": {"any.type": {"$in": [<owners>]}}}` on
`…/objects/query[/subscribe]`. Declared user types carry properties and
a `layout` like any other; `page` carries neither — a client
that needs them declares its own document type.

#### Built-in `dataview` type

`dataview` is the built-in for **saved views** — a named, shareable way
of looking at a set of objects. A dataview is **its own object**: its
type is `dataview` and its `dataview.host` property names what the
views are over — any object, a type or a collection definition
included, which is how "views on a type" and "views on a collection"
work. One host takes as many dataview objects as a client needs.

```json
POST /v1/spaces/:spaceId/objects
{ "type": "dataview",
  "initialProperties": { "dataview": { "host": "<hostId>" } } }
```

A client finds a host's dataview objects with
`{"filter": {"any.type": "dataview", "dataview.host": "<hostId>"}}` on
`…/objects/query[/subscribe]`.

The type owns two records datasets under one part `views`
(`ui: {"type": "table"}`), in two levels: `dataviews`, one record per
dataview (a named, ordered table), and `views`, one record per view.
Both live **on the dataview object** — the `objectId` of every read and
write is the dataview object's id, never the host's. Hidden, like
`page`.

```json
// dataviews
{ "id": "default", "name": "Tasks", "icon": "✅", "pos": "a0",
  "creator": "<identity>", "createdAt": { "$date": "…" }, "modifiedAt": { "$date": "…" } }

// views
{
  "id": "default", "dataview": "default",
  "name": "All", "icon": "📋", "pos": "a0", "layout": "table",
  "query":          { "type": "plain", "filter": {…}, "sort": […], "groupBy": {…} },
  "layoutSettings": { "visible": […], "order": […], "widths": {…} },
  "localSettings":  { "widths": {…} },
  "creator": "<identity>",
  "createdAt": { "$date": "2026-08-20T17:06:40Z" },
  "modifiedAt": { "$date": "2026-08-20T17:06:40Z" }
}
```

`filter` and `sort` are the `/query` body shapes verbatim, so a view
feeds straight into `…/objects/query[/subscribe]`. `query`,
`layoutSettings` and `localSettings` are **opaque** — the server checks
only that each is an object; clients own the vocabulary and decide what
a rule naming a deleted property means. A view's `dataview` is required
but **not validated** against the `dataviews` dataset, and deleting a
dataview
does not cascade — orphan views stay readable and writable for the
client to delete or re-parent (`$set dataview`).

No bespoke endpoints and no `dataview` module: write through
`POST /v1/spaces/:spaceId/modify` with the dataview object's
`objectId` and `dataset: "dataviews"` /
`"views"`, read through `…/query[/subscribe]` — the dataview list
sorted `["pos", "id"]`, one dataview's views with
`{"filter": {"dataview": "<id>"}, "sort": ["pos", "id"]}` (indexed).
`name` + `pos` are required on a dataview,
`dataview` + `name` + `pos` + `layout` on a view; `creator` / `createdAt`
/ `modifiedAt` are server-stamped and reject client writes; every synced
field is `mutableBy: any` and any writer may delete a record.

Record ids are **client-supplied** (`idRule: user`) in both datasets —
ensure the default dataview and its default view with fixed ids plus
`upsert`, never create-on-open, or two devices mint two "All" views.
View ids are one namespace per dataview object, so a second dataview's
views take `<dataviewId>.<key>` ids. A deleted id is **burned permanently**:
re-upserting it returns `200` with a `rejections` entry and creates
nothing, so an ensure must inspect `rejections` and fall through to the
next id in a deterministic sequence (`default`, `default-2`, …). See
`24-data-views.md` § Ensuring the defaults.

`localSettings` is `scope: local` — this device's override of
`layoutSettings`, written with `"scope": "local"` on `/modify` (explicit
id, no upsert) and never synced. Column-drag autosave belongs there so
it does not push a change to every member.

Views are **shared** only; account- and device-private views are not
supported. Full model and the client grouping recipe:
`24-data-views.md`.

#### Built-in hidden type: `page`

`page` is a registered type an object **opts into** rather than a class
a user picks, so it is `hidden`: out of `GET …/types` unless
`?includeHidden=true`, resolvable by `GET …/types/:typeId` always,
`builtIn: true` with `xKey` equal to the id (which reserves `page`
against user definitions — `409 type.xkey_conflict`), static
(`400 type.registered` on every write), and present in every space by
construction — nothing installs it and nothing stamps it onto an
object: a client decides what type its objects have (`type` on
`POST …/objects`, or `POST …/properties/:objectId/type/page`).

It is the plain document. No properties; two parts. `body`
(`ui: {"type": "document"}`) names the editor module's
canonical storage collection, so an object of type `page` holds
`editor_blocks` and every `…/editor/editor_blocks/**` route works on
it. `discussion` (`ui: {"type": "chat"}`) names the chat module's, so
every page is also its own conversation (§ Chat). Optional: a client
that wants a plain body uses it; one with its own document types declares them with an editor part (§ Parts and
modules) — both address the same storage collection, and `page` is
always among the `owners` of `editor_blocks`. Being registered, `page` carries
no `layout`: an object of type `page` renders by the client's default.

### Collections

| Method | Path                                                          | Purpose                |
|--------|---------------------------------------------------------------|------------------------|
| GET    | `/v1/spaces/:spaceId/collections`                             | `CollectionsAPI.List`  |
| POST   | `/v1/spaces/:spaceId/collections`                             | `CollectionsAPI.Create` |
| GET    | `/v1/spaces/:spaceId/collections/:collectionId`               | `CollectionsAPI.Get`   |
| PATCH  | `/v1/spaces/:spaceId/collections/:collectionId`               | `CollectionsAPI.Patch` — name / description / icon / parentId / hidden / meta |
| DELETE | `/v1/spaces/:spaceId/collections/:collectionId`               | `CollectionsAPI.Delete` — members keep its id |
| GET    | `/v1/spaces/:spaceId/collections/:collectionId/properties`    | list the columns       |
| POST   | `/v1/spaces/:spaceId/collections/:collectionId/properties`    | add a column           |
| PATCH  | `/v1/spaces/:spaceId/collections/:collectionId/properties/:propId` | patch a column    |
| DELETE | `/v1/spaces/:spaceId/collections/:collectionId/properties/:propId` | remove a column   |

A **collection** is what an object is filed under — `any.collections`,
an array — next to the one type it IS (`any.type`). It is a group of
columns and nothing else: no parts, no layout, no datasets. A person
who is also a contact is one object with `type: profile` and
`collections: [<personId>, <contactId>]`, rendered by the profile
layout and carrying both property groups.

`POST …/collections` takes `{name?, description?, iconCid?, xKey,
parentId?, hidden?, meta?}` → `201 {"collectionId": "…"}`. **`xKey` is required**
and follows the type rules exactly: empty → `400 type.xkey_required`;
already a handle in the space, on either surface → `409
type.xkey_conflict` (`details: {xKey, existingCollectionId}`, or
`existingTypeId` when a type holds it), and so is a catalog handle
(`details: {xKey, catalogBundleId, usecase, spaceId}`). **Inline property definitions
are not part of collection create** — a `properties` key, or any other
unknown top-level key, answers `400 request.unknown_field` pointing at
`POST …/collections/:collectionId/properties`. `hidden` and `meta`
mean what they mean on a type, with one difference on PATCH: `null`
clears a collection meta key to `""` instead of removing it, so a
catalog setup, which writes only the keys a collection lacks, does not
seed a cleared key again.

`GET …/collections` → `{"collections": […]}`, each entry
`{id, name?, description?, iconCid?, xKey?, parentId?, builtIn?, hidden?, meta?}`:
the synthetic meta `collection` (the shape of collection objects — not
one objects are filed under, so a picker skips it), then every
registered collection, then the space's user collections.
Hidden collections stay out of the listing unless the request carries
`?includeHidden=true`; `GET …/collections/:collectionId` resolves them
always. The meta row and registered collections report `builtIn: true`,
registered ones with `xKey` equal to their id.

**`PATCH …/collections/:collectionId`** takes `{name?, description?,
iconCid?, parentId?, hidden?, meta?}`, at least one (`400 request.missing_field`):
absent keeps, an empty string clears a text field (`"parentId": ""` clears the parent), `meta` patches per
key. `204`; `400 collection.registered` on a built-in (or when `parentId` names a built-in/registered collection); `409 collection.cycle`; `400 collection.depth_exceeded`; `404
collection.not_found`; `410 object.deleted`. The same `collection.parentId` rules apply on `POST …/collections`, `POST …/properties/:objectId/set/collection`, and `POST …/modify`.

An id that names a user type answers `400 collection.not_a_collection`
on every route here — set it with
`POST …/properties/:objectId/type/:typeId` or read it through
`…/types/:typeId` instead. Unknown ids — a registered type's id
included — are `404 collection.not_found`, so a `200 []` properties list always means "the
collection exists and has no columns yet".

The four property routes are the type ones behind one owner parameter:
bodies, validation and error codes are § Types verbatim — a column
write on a registered built-in is `400 type.registered` there too;
`collection.registered` is the metadata PATCH above.
A collection's own row carries `__collection__` in `any.type` and its
handle at `collection.xkey`; like a type definition it may hold its own
`<collectionId>.<propId>` values, and it never matches
`{"any.collections": "<collectionId>"}` — a member query needs no
marker exclusion.

Filing an object is `POST …/properties/:objectId/collections/:collectionId`,
unfiling the matching DELETE (§ Properties).

**Deleting a collection** is `DELETE …/collections/:collectionId` →
`204`; the meta row `collection` or a registered collection is `400
collection.registered`, a user type id `400 collection.not_a_collection`,
an already-deleted id `410 object.deleted`, any other id — unknown or a
built-in or registered type's — `404 collection.not_found`; a reader or guest is `403
space.read_only` and a derived root `409 object.derived_undeletable`, as
on object deletion (§ Object deletion). Its members are not touched: each
keeps the collection id in
`any.collections` and its values for the collection's columns, and
`{"any.collections": "<collectionId>"}` still returns them. The server
does not clean them up because it cannot do it reliably: a device that
was offline can file an object under the collection after the delete,
and that change still syncs in. A bundle uninstall or conflict resolve
leaves members the same way.

So a client showing an object's collections ignores an id that is not a
known collection. Lists are not affected: no client lists the members
of a collection that no longer exists. To clean up, unfile the object
from the dead id — the unfile route does not check that the collection
exists. Filing under the dead id again is `410 object.deleted`.

#### Built-in collections: `miniapp`, `bin`, `template`

Three registered collections an object **opts into**, all `hidden`: out
of `GET …/collections` unless `?includeHidden=true`, resolvable by
`GET …/collections/:collectionId` always, `builtIn: true` with `xKey`
equal to the id (which reserves `miniapp`, `bin` and `template` against
user definitions — `409 type.xkey_conflict`), static (`400
collection.registered` on a metadata write), and present in every space
by construction.

**`miniapp`** — the sidebar entry: an object that runs an installed
bundle, or an ordinary object the user pinned. The space sidebar is the
list of members — `{"any.collections": "miniapp"}` minus `bin` members
and `miniapp.hidden`, sorted `["miniapp.pos", "id"]`. A collection,
not a type, so an app root keeps its own type slot (its
definition marker, or the type a pinned object has). Three properties:

- `bundle` (string) — the id of the installed bundle (§ Bundles —
  `system:wiki/v1`, a marketplace id, …), which is what a client
  needs to know what to open. Absent on a pinned object: the client
  renders it as the object it is. The bundle id is the app's whole
  identity — a client never guesses from the root's name.
- `pos` (string) — sidebar position, a lexid the client allocates
  (the wiki `pos` allocator); the server orders nothing.
- `hidden` (boolean, `checkbox`) — `true` takes the entry out of the
  sidebar without uninstalling anything; it is the supported "remove"
  for a catalog install.

Pin = `POST …/properties/:objectId/collections/miniapp`, unpin =
`DELETE …/properties/:objectId/collections/miniapp`; values through the
generic `POST …/properties/:objectId/set/miniapp`
(`{"patch": {"pos": "a0"}}`), the object must be in the collection.
Catalog miniapp roots (§ Catalog) — the wiki, collections, journal,
meetings, contacts, crm and the general chat — are filed under it from
their first change with `bundle` set to the bundle id plus any other
`miniapp` value the catalog declares; a value missing on an existing
root is healed at its next setup, filing the root first when it is not
yet a member. A client never removes a catalog root from `miniapp`: the
install would stay and become unreachable.

**`bin`** — the objects moved to the bin. Move to bin is
`POST …/properties/:objectId/collections/bin`, restore is
`DELETE …/properties/:objectId/collections/bin` — the plain filing
routes, no wire surface of their own. The server stamps two properties
on the move and clears them on restore: `movedAt` (datetime —
`{"$date": …}` on the wire, the server clock) and `movedBy` (string —
the account identity, the same encoding as `author` / `modifiedBy`).
The membership op and the stamps ride **one** synced change, so the
`changeId` the call returns names the move, a bin member never lacks
its stamps and a restored object never keeps stale ones; a second move
re-stamps. Clients filter members out of ordinary lists —
`{"any.collections": {"$nin": ["bin", "template"]}}`, templates
excluded by the same clause — and list the bin with
`{"any.collections": "bin"}` sorted `["-bin.movedAt", "-id"]` (not
indexed). Restore brings the object back as it was: unfiling is not a
delete, nothing else on the row changes, and the object keeps its type
throughout. Permanent deletion stays
`DELETE …/objects/:objectId`. The stamps are ordinary synced
properties: the server writes them, but a peer can write the namespace
directly, so a reader treats an absent stamp as unknown, never as "not
in the bin".

**`template`** — the templates. A template is an object of the type it
is for, filed under `template`; everything on it (name, values,
collections, body) is the pre-fill, and the collection adds `title`
(string — the picker label) and `version` (number — bumped by the
client when the template changes). `POST …/objects` with `from`
naming a template copies it, drops the marker and stamps
`any.template: {"id": "<templateId>", "version": <template.version>}`
on the new row. Ordinary lists exclude templates with the bin:
`{"any.collections": {"$nin": ["bin", "template"]}}`. The client
contract is `docs/31-templates.md`.

### Properties (values on objects)

| Method | Path                                                              | Purpose                          |
|--------|-------------------------------------------------------------------|----------------------------------|
| GET    | `/v1/spaces/:spaceId/properties/:objectId`                        | `PropertiesAPI.Get`              |
| POST   | `/v1/spaces/:spaceId/properties/:objectId/set/:ownerId`           | `PropertiesAPI.Set`              |
| POST   | `/v1/spaces/:spaceId/properties/:objectId/type/:typeId`           | `PropertiesAPI.SetType`          |
| POST   | `/v1/spaces/:spaceId/properties/:objectId/collections/:collectionId` | `PropertiesAPI.AttachCollection` |
| DELETE | `/v1/spaces/:spaceId/properties/:objectId/collections/:collectionId` | `PropertiesAPI.DetachCollection` |

`GET …/properties/:objectId` → `{record}`, the object's raw property
row — `any.type`, `any.collections` and every property value under its
owner's namespace.

`POST …/set/:ownerId` takes `{"patch": {"<propId>": value}}` (a
`null` value unsets; an empty patch is `400 request.missing_field`) and
returns the shared write result. **`ownerId` is the object's type or
one of its collections** — the namespace the values land in
(`<ownerId>.<propId>`); a definition object may also use its own id.
The route is scope-aware: every propId in the patch must resolve to the
SAME declared scope (synced, account or local — inferred from the
definitions); a mixed-scope or unknown-key patch is rejected. A value
set under an `ownerId` the object does not have — not its type, not a
collection it is filed under — is `400 dataset.not_declared`. Values pass the
descriptor gate (`400 property.format_violation`, § Types). A handle
change (`ownerId` `type` or `collection`, propId `xkey`) onto a handle
the usecase catalog declares is `409 type.xkey_conflict` (`details:
{xKey, catalogBundleId, usecase, spaceId, objectId}`) unless the object is the current winner root of a
catalog bundle declaring it; a patch that keeps the current handle passes
(docs/28-well-known-bundles.md § Handles).

**The type.** `POST …/type/:typeId` sets the object's one type
(`any.type`, a `$set`): a previous type is replaced, and its values and
dataset records stay as orphan data, read-tolerant. There is no unset:
every object has exactly one type (a raw `$unset` of `any.type` is
`400 membership.type_required`), and a meta id (`any`, `type`,
`collection`, `spaceIndex`) is never one (`400 membership.meta_type`).
Takes no body, returns `ModifyResult`.

**The collections.** `POST …/collections/:collectionId` files the
object under a collection (`any.collections`, `$addToSet`, idempotent),
admitting writes to its columns; the DELETE removes it (`$pull`,
idempotent). Set both at creation instead via `type` and `collections`
on `POST /v1/spaces/:spaceId/objects` when the object is new.

Both POSTs pre-flight their ids — `404 object.not_found` for an unknown
object, `404 type.not_found` / `404 collection.not_found` for an id the
space does not have, `410 object.deleted` for a deleted one, and
`400 type.not_a_type` / `400 collection.not_a_collection` when the id names the other surface —
because `any.type` and `any.collections` are synced DAG writes with no
validation behind them, so a typo would replicate permanently. Neither
DELETE checks anything: they are the repair path for a row that already
carries a bogus id.

Clearing a type or unfiling a collection is **not** a delete: values in
that namespace and records in the type's datasets stay as orphan data,
read-tolerant by design, and setting it again brings them back into
view. See `08-clients.md` § 2 "Preflight-validate writes against the
object's owners". Setting a type that declares a reserved module is
`400 type.reserved_carrier` (§ Parts and modules).

The built-in `bin` is the one collection these routes treat specially:
`POST …/collections/bin` also stamps `bin.movedAt` / `bin.movedBy` and
the DELETE clears them, in the same change as the membership op
(§ Collections → Built-in collections).

### Chat (the `chat` module)

| Method | Path                                                                     | Purpose                  |
|--------|--------------------------------------------------------------------------|--------------------------|
| POST   | `/v1/spaces/:spaceId/objects/:objectId/chat/messages`                         | send a message           |
| PATCH  | `/v1/spaces/:spaceId/objects/:objectId/chat/messages/:msgId`                  | edit own message         |
| DELETE | `/v1/spaces/:spaceId/objects/:objectId/chat/messages/:msgId`                  | delete own message       |
| POST   | `/v1/spaces/:spaceId/objects/:objectId/chat/messages/:msgId/reactions/:emoji` | toggle own reaction      |
| POST   | `/v1/spaces/:spaceId/objects/:objectId/chat/read-all`                         | mark everything read     |
| POST   | `/v1/spaces/:spaceId/objects/:objectId/chat/messages/:msgId/read`             | mark msg + all above read |
| POST   | `/v1/spaces/:spaceId/objects/:objectId/chat/messages/:msgId/reactions-read`   | mark msg's reactions read |

A chat is an object holding the `chat_messages` storage collection —
served by the compiled-in `chat` module, which an object holds while
its type has a part declaring `{"module": "chat"}`
(§ Parts and modules). Any type may declare it — a user type, next to
an editor part or alone, or a bundle's root — and every object of such
a type is its own conversation, created with `POST …/objects` like any
object. The built-in `page` and the catalog's `task` and `bookmark`
declare one next to their body: the object's discussion. The module
admits only its canonical dataset (a keyed chat dataset is `400 dataset.decl_invalid`), so an object holds at most one
transcript. The routes below write into it; a write on an object whose
type declares no chat is `400 dataset.not_declared`. A copy (`from`,
§ Objects) of a chat-bearing object starts with an empty transcript:
messages are their authors' (`creator` and `createdAt` come from the
change envelope) and never travel.

**The general chat.** Every space has one well-known chat, installed by
the catalog's `general-chat` usecase, on regular spaces and 1-1s alike.
Set it up (§ Catalog) and use the root it returns as the `<objectId>`
below:

```
POST /v1/catalog/general-chat/setup
{ "spaceId": "<spaceId>" }
→ 200 { "usecase": "general-chat", "bundles": [ { "id": "system:general-chat/v1",
        "bundle": { "rootId": "<chat object>", "derived": true, ... },
        "installed": true|false, "typeId": "<chat object>" } ] }
```

The install is `system:general-chat/v1`: a **derived**, **hidden**
root that is its own type definition (handle `general_chat`, `layout
{"type": "chat"}`) with one `chat` part — a definition hosts
itself, so it takes
`chat/messages` writes from the first call — and is filed under the
`miniapp` collection (`bundle = system:general-chat/v1`), so the chat
is a sidebar entry
like every other app (§ Built-in collections). Setup is adopt-or-install
and idempotent — every client, member and device lands on the same
object, and because the root is derived its id is a function of the
space and the bundle id: computed offline, two sides of a 1-1
included, so the chat can never fork into two parallel conversations
(chat content cannot be merged across objects — `creator` and
`createdAt` come from the change envelope). The price is permanence:
a derived root cannot be deleted (§ Bundles → Derived roots). Other
chats have none of this: a user chat is one object among its type's,
deletable, and one device's duplicate is a second chat. That includes
an object created with the general chat's own hidden type — one more
chat with the chat layout, not the general chat, which is the
registry's `rootId` and never "the object of type `general_chat`".
Clients that
want to react to "the general chat exists" subscribe to the space's
`bundles` dataset (§ Bundles) or to the root's `chat_messages`.

Read tracking: `…/:msgId/read` marks the message and everything
ordered before it (`_ver.id` order) read; `…/read-all` clears the
whole chat. `…/:msgId/reactions-read` clears the unread **reaction(s)**
on that message — a reaction is a change ordered *after* its target
message, so `…/:msgId/read` (which cuts at the message's own `_ver.id`)
never covers it; this route lets a client that has shown the reaction
to the user clear it. **Scope caveat:** the underlying `MarkRead` covers
the reaction **and its causal ancestry**, so it also marks read any
unread *message* the reactor had already seen when they reacted
(everything causally before the reaction); messages that arrived *after*
the reaction stay unread — that surviving tail is what still
distinguishes it from `read-all`. In the target case (a reaction on an
already-read message) the ancestry holds nothing unread, so only the
reaction clears; when unread messages coexist, mark the visible ones
read first so the only extra thing this clears is messages the user has
already seen. It is a no-op (still `204`, never `404`) on a message with
no unread reactions. `read-all` and `reactions-read` answer `404
object.not_found` for a chat that is not in this space. All three return
`204`, are idempotent and
forward-only (no mark-unread), work offline, and sync across the
account's devices.
Read state is private — no read receipts. The SDK materializes
per-message `unread` / `unreadMention` / `unreadReactions` flags
(filterable) and per-chat `unreadCount` / `unreadMentions` /
`unreadReactionsCount` row properties (nested under the type
container on the row: `chat.unreadCount`). When to call what — including
the viewport rule and the unread divider — is covered in
`16-chat.md`.

Liveness goes through the per-object query/subscribe endpoint with
`dataset=chat_messages`:

```
POST /v1/spaces/:spaceId/query/subscribe
{ "objectId": "<chatObjectId>",
  "dataset":  "chat_messages",
  "sort":     ["-_ver.id", "-id"],
  "limit":    50 }
```

Subscribe descending (`-_ver.id`, then `-id` for messages one change
created) with a `limit`: the window holds the
*newest* `limit` messages, so new arrivals enter it. Ascending would pin
the oldest `limit` and new messages would never appear. Always set a
`limit` — an unbounded subscribe risks overflowing the mailbox.

New incoming messages arrive in `added`; edits and reaction toggles in
`updated`; deletes in `removed` (`reason: "deleted"`), next to the
oldest message sliding out as `displaced`. `added.doc` carries the full
message body — no follow-up read needed. See `04-events.md`.

#### Message wire shape (read path)

This is what `POST /query` and `/query/subscribe` return for a
`chat_messages` record. The write endpoints (send / edit / delete /
react) do NOT return this — they return the shared write result
`{versionId, changeId, recordIds}` (see § Write responses); the message
body is always read back through the query path.

```json
{
  "id":               "<change-derived id>",
  "creator":          "<accountId>",
  "createdAt":        {"$date": "2026-05-01T21:00:00.000Z"},
  "modifiedAt":       {"$date": "2026-05-01T21:00:00.000Z"},
  "replyToMessageId": "<msgId>",
  "agent": {
    "name": "bao", "debugLink": "any://<spaceId>/<debugObjId>#turn_3", "done": true,
    "outcome": "interrupted"
  },
  "text":             "**hi** _there_",
  "mentions":         ["<identity1>", "<identity2>"],
  "attachments": {
    "a1": { "type": "link",  "link": "any://abc/def" },
    "a2": { "type": "image", "link": "https://example.com/x.png" }
  },
  "context":          { "spaceId": "<spaceId>", "objectId": "<objectId>", "view": "object" },
  "control":          { "kind": "break", "hard": false },
  "reactions":        { "👍": { "<id1>": {"$date": "2026-05-01T21:00:00.000Z"},
                                "<id2>": {"$date": "2026-05-01T21:00:05.000Z"} } }
}
```

A record may additionally carry the device-local read-tracking flags
`unread` / `unreadMention` / `unreadReactions` (booleans, `x-scope`
local). They are not part of the synced message — each device
materializes its own values via `POST …/modify` with
`{"scope":"local"}` (§ Modify records) and they never appear on other
devices. Filterable like any field: `{"filter":{"unread":true}}`.

`createdAt` and `modifiedAt` are server-stamped instants
(`{"$date": "<RFC 3339>"}`) taken from the change envelope's clock,
which is second-resolution — display-only. A message edited within
the second it was sent carries equal stamps, so an "edited" marker
comes from `_ver`, not the clock: `_ver.text != _ver.id` means the
message was edited after creation, since every edit writes `text`
(`_ver.id` is the creation marker, set once; `_ver.<path>` advances
with every write to that path). `text` is markdown; rendering is the
client's.

`mentions` is server-DERIVED (`x-scope` derived) — never accepted from
a client: the send route has no such field and a direct `$set` via
`POST …/modify` is rejected (400 `dataset.validation`). At change
materialization the handler extracts every mention link
(`any://u/<identity>`, the legacy `any://m/<spaceId>/<identity>` form
included, docs/19-links.md) from `text`
(deduped, first-occurrence order, capped at 64 — with the reply
fold-in always retained: when the cap is hit, the last text mention
yields the slot, so link-stuffing can't squeeze the replied-to author
out) and, when
`replyToMessageId` is set, folds in the replied-to message's creator —
a reply is a ping to the original author, and folding it in at write
time keeps every consumer (badge, push, "mentions of me") a single
indexed field check (`{"filter":{"mentions":"<identity>"}}`,
sparse multikey index with `_ver.id` tiebreak). Edits re-derive the
array from the new text. Omitted when the message mentions nobody.
Reply-derived entries are not distinguished from text mentions.
Client recipes: docs/16-chat.md § Mentions.

`agent` is an optional, create-only group the sender sets to mark the
message as written by an agent acting on the signer's behalf (vs typed
by the signer directly). It is NOT cryptographically verified —
`creator` is still the change signer; the group is a UI hint. Fields:

- `name` — required, non-empty, ≤ 256 bytes. Display label.
- `debugLink` — optional, non-empty when present, ≤ 2 KiB. Opaque to
  the server; by convention `any://<spaceId>/<debugLogObjectId>` with
  an optional `#turn_<n>` fragment (1-based LLM-turn ordinal) so a UI
  can deep-link "go to debug" from the message to the turn that
  produced it.
- `done` — required boolean. Liveness: `false` means the run that
  produced this message is still going; clients cycle a typing
  indicator while the *last* message in a chat is an agent message
  with `done: false`. Every run must end with a `done: true` message.
- `outcome` — optional, non-empty when present, ≤ 64 bytes, opaque to
  the server. How the run behind a `done: true` message ended when it
  did not end normally — `interrupted` (the user stopped it), `error`
  (it died); absent on a normal reply. Clients key a stop mark or a
  warning on it instead of parsing the text.

No unknown sub-fields. Immutable post-create as a group. Typical use:
an agent subscribed to `chat_messages` ignores its own messages
(`agent` present) and only responds to human ones (`agent` absent).
Omitted from responses when unset.

`attachments` is an optional map keyed by short opaque
ids (1–64 chars, `[A-Za-z0-9_-]+`); each entry is `{type, link}`, both
required. `type` (≤ 64 bytes) is an open enum — known values are
`"link"` and `"image"`; clients fall back to rendering `link` as a
plain anchor for unknown types rather than dropping the entry. `link`
is ≤ 2 KiB. Up to 32 attachments per message; violations are
`400 chat.attachments_invalid`. The author can replace the whole map
on edit (§ Edit / delete); a single entry is never patched in place.

`context` is the sender's view at send time — the page on screen when
they hit send: `spaceId` (required), `objectId` (the open object /
collection / record, when there is one), `view` (the client's view
kind — an open string such as `object`, `collection`, `mail`, `files`).
Optional, create-only, immutable. It is how an agent reading the chat
resolves "here" / "this page"; there is no timestamp on it because the
message's `createdAt` is when the user was there. Ids ≤ 256 bytes,
`view` ≤ 64; an unknown sub-key or an empty `spaceId` rejects 400
`chat.context_invalid` (HTTP) / `field_not_allowed` (handler).

`control` is a client's signal to the agent serving the chat, carried
on a message of its own (`text` may be empty):
`kind` (required, an open string ≤ 64 bytes the agent interprets —
`break` asks the run in flight to stop), `hard` (optional boolean:
stop now, vs. wrap up at the next turn). Optional, create-only,
immutable; the server stores it opaquely. A client renders it as a
marker in the thread, never as a bubble, and the agent never reads it
as content. An empty `kind` or an unknown sub-key rejects 400
`chat.control_invalid` (HTTP) / `field_not_allowed` (handler).

`reactions` ships in the shape it has in storage: emoji →
`{accountId: {"$date": …}}`, the leaf being the instant that identity
added the emoji (server-derived from the change; whatever a client
sends is overridden). `/query` and `/query/subscribe` return the same
shape; clients sort by the leaf instant for arrival order. Only the
change's signer can write into `reactions.<emoji>.<their-identity>`.

#### Send

`POST /v1/spaces/:spaceId/objects/:objectId/chat/messages`

```json
{ "text": "hello", "replyToMessageId": "abc",
  "agent": { "name": "bao", "debugLink": "any://sp/dbg#turn_2", "done": false },
  "context": { "spaceId": "<spaceId>", "objectId": "<objectId>", "view": "object" } }
```

Body: `{text, replyToMessageId?, agent?, attachments?, context?,
control?}` (closed set). `text` is required unless `attachments` or
`control` is present — a photo sent with no caption is an ordinary
message, so `text` may be `""` or omitted then. A message with none of
the three is `400 chat.text_required`. `text` is ≤ 32 KiB
(`400 chat.text_too_long`). `replyToMessageId` is optional, ≤ 256 bytes
(`400 chat.reply_id_invalid`), and a soft reference — the server
doesn't validate that the target exists (when it does, its creator is
folded into the derived `mentions`). `agent` is optional (sub-field
rules in § Message wire shape; `400 chat.agent_invalid`). Returns 201
with the shared write result — `recordIds[0]` is the server-derived
message id. Read the message back via the query path above.

#### Read

Reads go through the per-object query primitive with
`dataset=chat_messages`:

```
POST /v1/spaces/:spaceId/query
{ "objectId": "<chatObjectId>",
  "dataset":  "chat_messages",
  "sort":     ["-_ver.id", "-id"],
  "limit":    50 }
```

Sort descending (`-_ver.id`, then `-id`) with a `limit` — that loads the *newest*
page first, the usual chat default. `_ver.id` is the record's `VersionId`
at creation — its position in the any-sync DAG (lex-monotonic, per-change
DAG order) — so sorting by it is logical DAG order, not wall-clock time.
It's stamped once at creation and never bumped by edits, so that order is
stable across edits; only the read direction flips.
Page backward into history as a client-side two-step: take the oldest
message from the page you have, then chain a second query with the same
sort and `filter: {"$or": [{"_ver.id": {"$lt": <v>}}, {"_ver.id": <v>,
"id": {"$lt": <id>}}]}` (older messages), where `<v>` and `<id>` are that
message's `_ver.id` and `id`: the records one change creates share a
`_ver.id`, so the cursor carries the `id` tiebreak. Always
set a `limit` so a long history can't produce a huge response; reverse
each page client-side for oldest-at-top display. See `08-clients.md`
§ 4 for the full read/write recommendations.

#### Edit / delete (own only)

`PATCH .../chat/messages/:msgId` body `{ "text": "...", "attachments"?: {...} }`
replaces the text (required, ≤ 32 KiB) and bumps `modifiedAt`.
`attachments`, when present, replaces the whole map with the same rules
as send (`400 chat.attachments_invalid`); `{}` removes every
attachment; absent keeps them (an empty `text` re-writes them as the
server last read them); `null` is refused. Text and attachments land
in one change. `text` may be empty only while the edited message keeps
an attachment; otherwise `400 chat.text_required`.
`DELETE .../chat/messages/:msgId` tombstones the record. Both return
`200` with the shared write result
`{versionId, changeId, recordIds}` (`recordIds=[msgId]`), `403
chat.not_author` for non-authors, and `404 chat.not_found` for unknown
ids. The handler enforces the same rules for peer-originated changes.

#### React (toggle)

`POST .../chat/messages/:msgId/reactions/:emoji` (no body) toggles the
caller's reaction; `:emoji` is non-empty and ≤ 64 bytes
(`400 chat.emoji_invalid`). The CRDT op is `$set` (add) or `$unset` (remove)
on the leaf `reactions.<emoji>.<callerId>`; the value on add is the
triggering change's instant, server-derived. Because the leaf is
unique per (emoji, identity), two clients toggling at the same time
can't corrupt each other. Returns `200` with the shared write result
`{versionId, changeId, recordIds}` (`recordIds=[msgId]`); read the
updated `reactions` back via the query path.

### Read state

| Method | Path                                    | Purpose                            |
|--------|-----------------------------------------|------------------------------------|
| GET    | `/v1/spaces/:spaceId/read-state/unread` | `Space.ReadState().UnreadSince`    |

`GET …/read-state/unread?cursor=<cursor>&limit=<n>` lists the changes
that became unread on this device after `cursor` and still are, across
every object of the space, oldest arrival first:

```json
{ "changes": [ { "objectId":  "<objectId>",
                 "dataset":   "chat_messages",
                 "recordIds": ["<recordId>"],
                 "tags":      ["message", "mention"],
                 "changeId":  "<changeId>" } ],
  "cursor": "<cursor>" }
```

- `tags` are the read-tracking labels of the change's dataset. Chat
  uses `message`, `mention` and `reaction` (`16-chat.md`).
- `cursor` is opaque: send back the one the previous call returned.
  With no `cursor` the call returns no changes and a cursor at the
  present. A cursor issued before the account's local store was
  rebuilt is answered the same way.
- `limit` defaults to 100 and is capped at 1000. A page as long as the
  limit in effect may have more behind it.
- Only additions are listed. A change read or deleted since is gone
  from the feed; flags and counters carry removals. A change that
  replaces an unread one (a further edit of a message that mentions
  you) is a new change and is listed too.
- The order is arrival on this device. A device that is catching up
  lists history as it applies it (`16-chat.md` § Desktop
  notifications).
- The server keeps nothing between calls.

Errors: `400 request.invalid_field` for a malformed `cursor` or a
`limit` that is not a positive integer; the tech space answers
`405 space.unsupported`. A well-formed cursor is not checked further:
one issued for another space, or before the store was rebuilt, starts
at the present. Marking read is a module write (§ Chat). CLI:
`any read-state unread`.

### Files (files v2)

Full model — storage tiers, durability states, cache/offload, variants
— in [`docs/17-files.md`](17-files.md). Files always bind to an
existing object; the SDK stores one `payloads` row per file on a
derived per-object child. The file **bytes ride plain HTTP** — upload
is a raw POST body, download a raw GET response. Everything else is the
usual JSON.

| Method | Path | Purpose |
|--------|------|---------|
| POST   | `/v1/spaces/:spaceId/objects/:objectId/files`                 | attach a file (raw body upload) → 201 `FileInfo` |
| POST   | `/v1/spaces/:spaceId/objects/:objectId/files/query`           | snapshot one object's payload rows |
| POST   | `/v1/spaces/:spaceId/objects/:objectId/files/query/subscribe` | live windowed view of the same (SSE) |
| GET    | `/v1/spaces/:spaceId/files`                                   | list files (`?objectId=`, `?limit=`) |
| GET    | `/v1/spaces/:spaceId/files/stats`                             | aggregate durability counts |
| GET    | `/v1/spaces/:spaceId/files/subscribe`                         | file durability transitions (SSE) |
| GET    | `/v1/spaces/:spaceId/files/:fileId`                           | one file's info |
| GET    | `/v1/spaces/:spaceId/files/:fileId/content`                   | download the bytes (Range/206 supported) |
| GET    | `/v1/spaces/:spaceId/files/:fileId/status`                    | one file's durability status |
| POST   | `/v1/spaces/:spaceId/files/:fileId/pin`                       | schedule a full background fetch → 204 |
| POST   | `/v1/spaces/:spaceId/files/:fileId/retry`                     | make pending background work due now → 204 |
| POST   | `/v1/spaces/:spaceId/files/:fileId/offload`                   | drop local bytes (keep the file) → 204 |
| DELETE | `/v1/spaces/:spaceId/files/:fileId`                           | delete the file for every member → 204 |
| GET    | `/v1/files/cache`                                             | local cache size, all spaces |
| POST   | `/v1/files/cache/free`                                        | LRU-reclaim `{bytes}` → `{freed}` |
| POST   | `/v1/files/cache/sweep`                                       | one manual safety sweep → 204 |

Shapes: `FileInfo` is `{fileId, objectId, rootCid?, size, inline,
durable, cached, name?, mime?, variant?, variantOf?}` (list:
`{files: [FileInfo]}`); status is `{fileId, objectId, state, cached,
attempts?, lastErr?}` with `state` one of `durable` / `inflight` /
`limited` / `plan_required` (also the payload of the `status` frames on
`…/files/subscribe`); stats is `{total, durable, inflight, limited,
planRequired}`; `GET /v1/files/cache` is `{size}`.

Errors use the `file.*` namespace (`docs/06-errors.md`): unknown
fileId/objectId → `404 file.not_found`, offload of the only copy →
`409 file.not_durable`, content not fetchable yet →
`409 file.not_available` (retry later), broken variant pairing →
`400 file.variant_invalid`. An attach to a deleted object answers
`410 object.deleted` (a typed upload before its body is read); a file
whose object was deleted answers `404 file.not_found`, and the object
lists no files.

#### Upload (attach)

The **raw request body is the file** — no JSON envelope, no multipart.
Metadata rides outside the body:

- `Content-Type` header + `?name=` → stored mime, resolved by the
  **precedence below** and fixed at attach,
- `?name=` → stored user-facing name. A name without an extension
  gains the one the resolved mime implies, **for binary content only**
  (`?name=pasted` + PNG bytes → `pasted.png`), so a download lands on
  disk as something the OS can open. Text keeps its name — `Makefile`,
  `Dockerfile`, `LICENSE` come back unchanged — and an extension the
  caller supplied is never rewritten ("has an extension" means a short
  alphanumeric suffix with a letter in it, so `Screenshot at 10.32.11`
  still gains `.png` and `v2.0` gains `.pdf`),
- `?variant=` + `?variantOf=` → attach the content as an alternate
  representation (e.g. a thumbnail the client rendered) of an existing
  file **on the same object**. Both or neither
  (`400 file.variant_invalid`).

**Mime precedence** — three signals, strongest first:

1. **The `Content-Type` header**, taken at its word (parameters
   stripped; a malformed parameter does not void the type before it).
   Only the tool defaults that cannot be a file's type —
   `application/octet-stream`, `binary/octet-stream`,
   `application/unknown`, `application/x-www-form-urlencoded` (what
   `curl --data-binary` sends) — plus an absent header and an
   unparseable type mean "the caller didn't say" and fall through.
   `text/plain` is honoured as text but refined by the name as in
   step 3: it is what `fetch()` sends for a string body, and it says
   "text", not which text.
2. **The content** — magic numbers over the first 4096 bytes. Covers
   png/jpeg/gif/webp/heic/avif/tiff, pdf, mp4/quicktime/webm,
   mp3/m4a/flac/ogg, zip/OOXML and more. A binary signature beats the
   name: a file *named* `.png` whose bytes are a PDF stores
   `application/pdf`.
3. **The name's extension, within text.** Text formats carry no
   signature, only conventions the sniffer guesses at (a markdown
   README opening with a badge `<p>` matches the HTML tag list; two
   lines with a comma each match the CSV rule), so for text the name
   decides: `.txt .md .markdown .csv .tsv .html .htm .css .js .mjs
   .json .xml .svg .yaml .yml` map to their types whatever the
   sniffer's sub-verdict. Without a known extension the sniffer's
   signature-backed text verdicts stand (json, xml, svg, shebang
   scripts, …) and its heuristic ones (html, csv, tsv) collapse to
   `text/plain`. Other extensions are not consulted: `main.go` is
   `text/plain`.

Content that cannot be placed leaves the mime **unset** rather than
asserting `application/octet-stream`: absent and "unknown" are
different claims, and the download route already falls back. The body
still streams — at most the 4096-byte sniff window is buffered, and
only when the header left the type open (a typed upload is never
read before the SDK's own checks run).

```
curl -X POST -T photo.jpg -H 'Content-Type: image/jpeg' \
  'localhost:2046/v1/spaces/SP/objects/OBJ/files?name=photo.jpg'

// 201
{ "fileId": "…", "objectId": "OBJ", "rootCid": "bafy…", "size": 482113,
  "inline": false, "durable": false, "cached": true,
  "name": "photo.jpg", "mime": "image/jpeg" }
```

This route is exempt from the global 1 MB body limit (as are the
avatar upload and the local-store import) — the body streams straight
into the SDK. Files < 4096 bytes take the
**inline tier** (`inline: true`, no `rootCid`, durable by
construction, riding the CRDT row itself); larger files are encrypted
and content-addressed locally (`<account-dir>/files/`), then backed up
to the network's fileV2 broker. The backup **never runs inside the
attach request**: attach queues it and returns `durable: false`
(`durable: true` only for inline files and content already backed up in
the space), so attach latency is local work only. A persistent
background queue starts the upload at once and retries when the broker
is unreachable or refuses; watch `/files/subscribe` or poll
`/files/:fileId/status` for the `inflight → durable` flip.

#### Download (content)

`GET /v1/spaces/:spaceId/files/:fileId/content[?variant=]` serves the
file's verified plaintext as a **regular HTTP resource**: stored mime
as `Content-Type` (octet-stream fallback — sniffing happens at attach,
never here),
`Content-Disposition: inline; filename=…` from the stored name,
`Content-Length`, and full **`Range` / 206** support (the underlying
reader is seekable). Browser tags work directly:

```html
<img src="http://127.0.0.1:2046/v1/spaces/SP/files/FILE/content">
```

A tag sends no token. On a managed server that requires one the URL gets a
signature, `?sig=`, beside `variant` (`docs/32-local-auth.md` § File links).

Content not yet local streams in on demand — from a peer holding the
file (local-network or global p2p), otherwise (or when the peer fails)
from the network's public read base; every fetched block persists, so
repeated reads accrete toward a complete local copy. When the first
byte of the requested range is not local and not fetchable from either
source — no reachable peer holds it, and the file is not durable yet,
the network advertises no public read base, or the public read cannot
reach its host or gets a 429 or 5xx — the reply is
`409 file.not_available`, never a 2xx with an empty body: a
**retry-later resource state**, not a fault. A source lost after the first byte cuts the body
(`docs/17-files.md` § Download semantics). The signal that the file
became fetchable is the row's `networkSign` appearing (a row-update
event on `…/files/query/subscribe`, or `durable: true` on a re-GET);
for a row that already has it, the network coming back.

#### Payload-row query / subscribe

`POST …/objects/:objectId/files/query[/subscribe]` is the windowed
query/subscribe primitive over ONE object's payload rows — needed
because the `payloads` dataset lives on a derived child object whose
id clients don't know, so the generic `/query` can't reach it. Body
and SSE frames are identical to the generic per-object query minus
`objectId` / `dataset` (`filter / sort / limit / offset / includeTotal /
projection` + subscribe opts).
Rows expose the **cleartext fields only** (`id`, `rootCid`, `size`,
`networkSign`, `objectId`) — the sealed member meta (name, mime, key)
never appears here; use `GET /files` for typed access. Returns
`404 file.not_found` until the object's first file is attached (the
backing dataset materializes on first Attach) — fall back to
`GET /files?objectId=` until then.

#### File cache (account-wide)

The three `/v1/files/cache*` routes are SDK-level (bytes held across
ALL spaces), so like `/sync-status/subscribe` they sit outside the
space group. `free` drops least-recently-used content that is **safe
to drop** (backed up or unreferenced — never the only copy) and
returns the bytes actually freed; `sweep` is the manual trigger of the
safety pass that otherwise runs only when `files.gcInterval` is
configured (`docs/05-config.md`).

### Members

| Method | Path                                                 | Purpose                            |
|--------|------------------------------------------------------|------------------------------------|
| GET    | `/v1/spaces/:spaceId/members`                        | `MembersAPI.List`                  |
| GET    | `/v1/spaces/:spaceId/members/me`                     | `MembersAPI.Me`                    |
| GET    | `/v1/spaces/:spaceId/members/requests`               | `MembersAPI.JoinRequests`          |
| GET    | `/v1/spaces/:spaceId/members/subscribe`              | `MembersAPI.Subscribe` (SSE)       |
| GET    | `/v1/spaces/:spaceId/members/:identity`              | `MembersAPI.Get`                   |

A `Member` is `{identity, permission, status, name?, description?,
iconCid?, requestRecordId?}`; `permission` and `status` are strings
(§ Permission / status strings). `requestRecordId` is non-empty only on
a pending-request entry — pass it to `POST /v1/spaces/:id/acl/accept`.
`GET …/members/requests` → `{requests: [{recordId, identity, name?,
description?, iconCid?}]}`. An unknown identity on
`GET …/members/:identity` is `404 members.not_found`.

This is the **authoritative per-space roster with rights**: each row
carries the member's `permission` (the role) alongside the profile
(`name` / `iconCid`, resolved from the same identityRepo cache that feeds
the [identities directory](#identities-account-global-directory), with
the join-time metadata as the always-present baseline). For a roster with
roles, this one call is all a client needs — the directory is
account-global and carries no rights.

```json
// GET /v1/spaces/:id/members
{
  "members": [
    { "identity":"A6ux…",
      "permission":"owner",
      "status":"active",
      "name":"Alice",
      "iconCid":"…" }
  ],
  "rotationPending": false
}
```

`rotationPending` (`ACL.RotationPending`) is `true` while members
removed without a read key change still hold the current key, which is
how an admin or the owner of a parent removes members of a child
(§ Child spaces → Rotation pending). It reads `false` on every other
space.

`GET …/members/subscribe` streams membership changes as `event: member`
frames carrying `{kind, member, previous}` — `kind` is `added` /
`changed` / `removed`, `previous` the pre-change row (`null` on
`added`). Same `ready` → `lagged` → `closed` envelope as the
sync-status streams (`04-events.md` § Members stream).

### Invites

| Method | Path                                                 | Purpose                            |
|--------|------------------------------------------------------|------------------------------------|
| POST   | `/v1/spaces/:spaceId/invites`                        | `ACL.CreateInvite` — one invite per space; `409 invite.duplicate` while one exists |
| GET    | `/v1/spaces/:spaceId/invites`                        | `MembersAPI.Invites`               |
| GET    | `/v1/spaces/:spaceId/invites/:recordId`              | `MembersAPI.Invites` — one record; `404 invite.not_found` |
| DELETE | `/v1/spaces/:spaceId/invites`                        | `ACL.RevokeAllInvites`             |
| DELETE | `/v1/spaces/:spaceId/invites/:recordId`              | `ACL.RevokeInvite`; `404 invite.not_found` |
| POST   | `/v1/spaces/join`                                    | `Service.Join` / `Service.JoinGuest` — body carries the share token; guest tokens are auto-detected |
| POST   | `/v1/spaces/:spaceId/guest-key`                      | `ACL.CreateGuestKey` — public read-only access; idempotent, owner only; `409 acl.no_guest_role` in an organization or a child space |
| DELETE | `/v1/spaces/:spaceId/guest-key`                      | `ACL.RevokeGuestKey` — rotates the read key; old tokens die; `409 acl.no_guest_role` in an organization or a child space |

Mint:

```json
// POST /v1/spaces/:id/invites
// → 201
{ "spaceId":"bafyrei…", "inviteToken":"5ZHbdx…" }
```

`inviteToken` is a base58-packed `(spaceId, invitePrivKey)` produced
by `space.EncodeInvite`. Minted invites are request-to-join: a listed
invite's `permission` is `"none"` — the role is chosen by the owner at
`/acl/accept`, not carried by the invite. A space holds one such invite
at a time: a mint while it exists is `409 invite.duplicate` and
replaces nothing (without a write plan, `409 account.plan_required`
precedes `invite.duplicate` for the space owner because shareability is
checked first, whereas an admin minting on an already-shareable space
hits `409 invite.duplicate` first).
Revoke the invite (`DELETE …/invites/:recordId`, or
`DELETE …/invites`) to mint another. The check reads this device's copy
of the ACL: a mint fails when another invite reaches the ACL while it
runs, or has not reached this device yet, and is safe to repeat. Once
the device has that invite, the repeat is `409 invite.duplicate`. The
owner and the admins mint; a
mint by any other member is `403 acl.forbidden`. An admin accepts a
request at any role below `admin`: the `admin` role is the owner's to
give (§ ACL operations). The owner's mint first
makes the space shareable on the coordinator: one that would take the
owner past the plan's shared-spaces limit (`GET /v1/account/limits`) is
`409 acl.limit_reached`; the guest key and a direct add share a space
the same way. The invite record itself is `409 acl.limit_reached` on a
plan that allows at most one reader and one writer (§ ACL operations).
On a derived space all three answer `409 space.derived_unshareable`.

The three need the space on the network. For a space the coordinator
does not know yet, the owner's call waits for the space's first push,
up to 20 seconds, and answers `409 space.not_pushed` when it has not
landed. The reply carries `Retry-After: 30`: the server tries the push
again every 30 seconds, and the space, the account's own, reaches the
network by itself. Repeat the call after that time. A child the
coordinator refused is not waited for: the mint and a direct add answer
the code of its refusal (§ Child spaces).

The 20 seconds bound that wait and nothing after it, so
`409 space.not_pushed` comes within the default request timeout of the
CLI (`--timeout`) and of the Go client (`internal/client`), 30 seconds.
Once the space is on the network the call goes on whatever becomes of
the request: a record that is published gets its key stored and its
accounts notified. From there the call has one minute in all, and each
request that publishes 30 seconds of it at most. A call cut by either
fails with `503 server.unavailable`, and a record that did land then
stands without its key or its notifications: an invite with a token
nobody holds, for which the next mint is `409 invite.duplicate` until
it is revoked, or an added account that is a member and was not
notified. A repeated add does not notify that account: it is a member,
and the repeat is `409 acl.already_member`.

A logout or a shutdown does not cancel the call. A logout waits for it
up to ten seconds; a call that goes on past them holds the account
until it ends, and a login to that account is `409 auth.account_in_use`
meanwhile. A shutdown waits for it up to twenty seconds, and the
process then exits with the call unfinished. In both the reply can be
lost.

Past the wait the call can outlast the caller: it goes on on the
server for up to that minute, longer than the 30 seconds of the CLI and
of the Go client. A client whose connection ended, or that got no
reply, reads the result where the space keeps it before it repeats the
call:

- the invite on `GET …/invites`, with its `inviteToken` on a device of
  the account that minted it;
- the guest key by calling `POST …/guest-key` again, which answers the
  same token;
- the added accounts on the members list (`GET …/members`). Read it
  before repeating a direct add, and add only the accounts it does not
  show: a batch that names an account that is a member by then answers
  `409 acl.already_member`, and nobody of it is added (§ ACL
  operations).

With no coordinator or node in reach the three answer
`503 network.unreachable`.

Owners share the token out-of-band; joiners pass it back verbatim:

```json
// POST /v1/spaces/join
{ "inviteToken":"5ZHbdx…",
  "metadata":{ "name":"Bob","iconCid":"…" } }
// → 202 {SpaceInfo}   request-to-join: status "joining" until the owner accepts
// → 201 {SpaceInfo}   guest token: the space loaded read-only
// → 202 {SpaceInfo}   guest token: the load continues in the background
```

A malformed or unrecognized `inviteToken` returns `400 invite.invalid`. A
request-to-join token whose invite the space's ACL no longer holds (the
owner revoked or replaced it) returns `410 invite.revoked`. The code also
covers an invite that never existed: any-sync cannot tell the two apart.
A revoked guest key is not refused here; the joined copy reads
`guest_revoked` (§ Guest key). A
token for a deleted space the account owns returns `409 space.deleted` or
`409 acl.space_deleted`.
A member token for a deleted guest space, and a guest token for a deleted
joined one, return `409 space.deleted`. A member token from an active member, or a guest token for a space this account tracks
outside guest mode, is `409 space.already_member` with `details.spaceId`,
also when the member's invite was revoked since; a guest token while the
account's member request is pending answers `202` with the `joining`
row. A token of a child space whose parent this account is not a member
of is `409 acl.not_parent_member`: the network refuses the join request,
and no row is written (§ Child spaces). A member token of a space whose
owner's plan allows at most one reader and one writer is
`409 acl.limit_reached` when the join posts a new request, with no row
written either; a request of the account that stands on the ACL
already, posted before the plan dropped, is not posted again, and that
join answers `202` with the `joining` row (§ ACL operations).

**Joining again.** A member token brings back a `deleted` row of a space
another account owns, on every device of the joiner's account. The answer
is `202` with the `joining` row:

- the account deleted the space and is still a member → the space loads
  and turns `active` with nothing for the owner to approve;
- the owner removed the account, declined the request, or the joiner
  withdrew it with `cancel-join` → a new request for the owner.

For a request-to-join the SDK posts the join request and writes a
`joining` row; the joiner watches the row (`GET /v1/spaces/:id`, or the
space-list subscribe) for the flip to `active` after the owner accepts.

The pending join is **account-wide**: the `joining` row syncs to every
device of the joiner's account, each of them reads the space as
`joining` (`GET /v1/spaces?status=joining` — the default list is
active-only; `GET /v1/spaces/:id` serves the row) and none
materializes it (`409 space.not_accepted` on every route that would
load it, members included). The device that observes the owner's
verdict settles the row for all of them — acceptance flips it to
`active` once that device has loaded the space (the others load
lazily), a decline or a `cancel-join` moves it to `deleted`. Every
device of the account may `cancel-join`, not only the one that
requested. `DELETE /v1/spaces/:id` on a `joining` row is a withdrawal
too, never a tombstone: the row reads `deleted` and stays re-joinable.

Listing returns one entry per active invite record — pass `recordId`
to the DELETE path to revoke a single invite, or DELETE the parent
collection to revoke all in one batch.

```json
// GET /v1/spaces/:id/invites
// → 200
{ "invites": [
  { "recordId":"bafyrei…", "permission":"none", "inviteToken":"5ZHbdx…" }
] }
```

`inviteToken` on a read is the SAME string the mint returned, recovered
from the minting account's synced custody (the ACL record itself
carries only the invite public key). It is present only on the devices
of the account that minted the invite — every other member, whatever
their role, gets the row without it — and absent too when custody is
missing or stale (the invite was minted without it, or replaced or
revoked on another device). Clients treat the field as optional and
fall back to "regenerate to get a shareable code".

#### Guest key (public read-only access)

`POST /v1/spaces/:spaceId/guest-key` mints a shared read-only guest
identity (one per space, idempotent — repeated calls return the same
token; owner only) and returns `201` with the same `{spaceId,
inviteToken}` shape. Anyone holding the token joins via the regular
`POST /v1/spaces/join` — the guest kind is encoded in the token and
auto-detected. No join request, no approval, no per-user ACL entry: the
space loads read-only (`ownRole:"guest"`); writes return
`403 space.read_only`.

An organization and its child spaces have no guest key: on one the
mint and the revoke answer `409 acl.no_guest_role`, whoever calls and
whether or not the network holds the space, on a device that stores it
(§ Child spaces).

`DELETE /v1/spaces/:spaceId/guest-key` revokes (`204`;
`404 guest_key.not_found` when none is active): the guest identity is
removed from the ACL and the read key rotates, so every guest copy
stops receiving new content and flips to `status:"guest_revoked"`
(local copy stays readable). A later create mints a fresh key — old
tokens die permanently.

Guests drop the space with the regular `DELETE /v1/spaces/:spaceId` —
for guest spaces the delete marker is non-terminal: a later
`POST /v1/spaces/join` with a valid guest token re-adds the space
(state re-pulls from the network).

### ACL operations

| Method | Path                                                 | Purpose                                    |
|--------|------------------------------------------------------|--------------------------------------------|
| POST   | `/v1/spaces/:spaceId/acl/accept`                     | `ACL.AcceptRequest` — grants permission    |
| POST   | `/v1/spaces/:spaceId/acl/decline`                    | `ACL.DeclineRequest`                       |
| POST   | `/v1/spaces/:spaceId/acl/permissions`                | `ACL.ChangePermissions` — batched          |
| POST   | `/v1/spaces/:spaceId/acl/remove`                     | `ACL.RemoveAccounts` — rotates read key    |
| POST   | `/v1/spaces/:spaceId/acl/add`                        | `ACL.AddAccounts` — direct add by identity |
| POST   | `/v1/spaces/:spaceId/acl/ownership`                  | `ACL.OwnershipChange`                      |
| POST   | `/v1/spaces/:spaceId/acl/self-remove`                | `ACL.RequestSelfRemove`                    |
| POST   | `/v1/spaces/:spaceId/acl/cancel-join`                | `Service.CancelJoin` — account-level, see below |
| POST   | `/v1/spaces/:spaceId/acl/stop-sharing`               | `ACL.StopSharing` — drops everyone, rotates|

Bodies (every successful op returns `204 No Content`):

```json
// POST /v1/spaces/:id/acl/accept
{ "requestRecordId":"bafy…", "permission":"writer" }

// POST /v1/spaces/:id/acl/decline
{ "identity":"A6ux…" }

// POST /v1/spaces/:id/acl/permissions
{ "changes":[
  { "identity":"A6ux…", "permission":"reader" },
  { "identity":"BcdE…", "permission":"admin"  }
] }

// POST /v1/spaces/:id/acl/remove
{ "identities":[ "A6ux…", "BcdE…" ] }

// POST /v1/spaces/:id/acl/add
{ "accounts":[
  { "identity":"A6ux…", "permission":"writer",
    "metadata":{"name":"Alice"} }
] }

// POST /v1/spaces/:id/acl/ownership
{ "newOwner":"A6ux…", "oldOwnerPerm":"admin" }
```

`self-remove`, `cancel-join`, and `stop-sharing` take no body. A missing
required field or an empty batch is `400 request.missing_field`; an
unknown permission string is `400 request.schema`; an identity listed
more than once on `remove` is `400 request.invalid_field`
(`details.field: "identities"`), and so is an account named twice on
`add` (`details.field: "accounts"`). `oldOwnerPerm` on
`ownership` is the role the previous owner keeps, `reader`, `writer` or
`admin`: it is required, and `none`, `guest` or `owner` is
`400 request.invalid_field`. Admins run these operations below their
own role. Giving the `admin` role — an `accept`, an `add` or a
`permissions` change at `admin` — and changing or removing an admin are
the owner's, and `403 acl.forbidden` for an admin. SDK refusals map to
`403 acl.forbidden` (insufficient permissions),
`404 acl.record_not_found` (no such ACL record),
`404 members.not_found` (`remove`, `permissions` or `ownership` names
an identity the ACL holds no account of; for `remove` also one removed
already, so a repeated remove reads as done, or a pending joiner, whose
request is declined instead) and
`409 acl.limit_reached` (the owner's plan is at its limit of readers or
writers for the space, or of shared spaces). A join request counts
against neither limit: the space takes it, and the refusal comes when
the owner accepts. A plan that allows at most one reader and one
writer admits nobody beside the owner: the coordinator then refuses
every ACL record that lets an account in, whatever role it leaves the
account with (an accept, a direct add, the guest key, an invite mint
and a new join request), and takes removals, read-key changes,
ownership changes and `cancel-join`. A `POST /v1/spaces/join` that
posts a new request then answers `409 acl.limit_reached`, and no row is
written. One whose request stands on the ACL already, posted before the
plan dropped, posts nothing and answers `202`: the refusal comes when
the owner accepts.

An `add` that names an account with a role in the space is
`409 acl.already_member`, for the whole batch: nobody of it is added,
no ACL record is sent, the space is not made shareable by the call and
no member is notified again. That is the caller, a member, and an
account whose direct-add invite is pending or declined, which is a
member in the ACL from the add on. The check reads this device's copy
of the ACL before any network request: it answers with no network, for
a space that is not pushed yet and on a child the coordinator refused.
An account another device added, whose record has not reached this
device, is not caught by it: the network refuses that add as a record
built on a stale ACL head, with another error, and the repeat answers
`409 acl.already_member` once the record has arrived. A batch that
names one account twice is `400 request.invalid_field`, with nothing
sent either; `409 acl.already_member` comes first when an account of
the batch holds a role.

In a child space `add`, `accept` and `ownership`
also answer `409 acl.not_parent_member` (§ Child spaces): an added
account, a joiner or a new owner that is not a member of the parent. In
an organization and in a child space `add`, `permissions` and `accept`
answer `409 acl.no_guest_role` when they name the `guest` role, for the
whole batch. Every ACL write — these routes, the invite and
guest-key writes, `POST /v1/spaces/join` with a member invite, and
`DELETE /v1/spaces/:spaceId` on a `joining` row — answers
`409 account.plan_required` when a sync plan is required to write to the
network, and `409 acl.space_deleted` while the network holds the space
as deleted or in pending deletion (§ Account → Deletion), and
`503 network.unreachable` when the coordinator or the space's nodes
cannot be reached or do not complete the call. An ACL write cut mid-way
may have landed: read the state before retrying it; a join and a
cancel-join are safe to retry.

`cancel-join` is the one ACL op that never resolves the space: a
pending join is never materialized, so the server posts the withdrawal
through the SDK's account-level `Service.CancelJoin`, which writes the
cancel record straight to the ACL chain the nodes serve — from any
device of the account. Afterwards the joiner's row reads
`status: "deleted"` account-wide — the end state an owner decline
leaves — and drops out of the default space list on every device;
`POST /v1/spaces/join` with a valid token re-requests and returns the
row to `joining` (a fresh ACL request, fresh `requestRecordId` on the
owner's side), and a direct add by the owner surfaces it as
`invite_pending`. Errors: `404 space.not_found` for an id this account
has no row for; `409 space.join_not_pending` when the row is not
`joining`, or when the owner accepted before the cancel landed — exactly
one side wins, and the row settles to `active` on its own; re-read
`GET /v1/spaces/:id` rather than retrying. A request that is already
gone from the chain with no membership behind it (declined, or
withdrawn from another device) is settled by the call itself: 204, row
`deleted`.

#### Permission / status strings

| Wire string | `space.Permission` |
|-------------|--------------------|
| `none`      | `PermissionNone`   |
| `reader`    | `PermissionReader` |
| `guest`     | `PermissionGuest`  |
| `writer`    | `PermissionWriter` |
| `admin`     | `PermissionAdmin`  |
| `owner`     | `PermissionOwner`  |

| Wire string | `space.MemberStatus`     |
|-------------|--------------------------|
| `unknown`   | `MemberStatusUnknown`    |
| `joining`   | `MemberStatusJoining`    |
| `active`    | `MemberStatusActive`     |
| `removed`   | `MemberStatusRemoved`    |
| `declined`  | `MemberStatusDeclined`   |
| `removing`  | `MemberStatusRemoving`   |
| `canceled`  | `MemberStatusCanceled`   |

An unknown permission value in a request body returns
`400 request.schema`.

### Sync status

| Method | Path                                                              | Purpose                                    |
|--------|-------------------------------------------------------------------|--------------------------------------------|
| GET    | `/v1/spaces/:spaceId/sync-status`                                 | `Space.SyncStatus().Space()`               |
| GET    | `/v1/spaces/:spaceId/sync-status/objects/:objectId`               | `Space.SyncStatus().Object`                |
| GET    | `/v1/spaces/:spaceId/sync-status/objects/:objectId/subscribe`     | per-object SSE (state-flip stream)         |
| GET    | `/v1/sync-status/subscribe`                                       | account-wide SSE — every space's rollup    |
| GET    | `/v1/spaces/:spaceId/sync-status/peers`                           | `501 sdk.not_implemented` — `/debug` is the diagnostic equivalent |

The two GETs are cheap; safe to call on a render tick. A space's
`state` is the first match of:

- `error` — the network refuses this client's protocol version;
- `offline` — no responsible node and no direct peer is connected;
- `plan_required` — network writes require a sync plan the account lacks;
- `syncing` — at least one object has heads no node or direct peer
  has confirmed;
- `synced` — a responsible node or a direct peer confirmed this
  space's heads in this run and nothing is pending;
- `unknown` — a peer is connected but none has confirmed yet.

An object id with no sync activity in this run reads `synced` when its
tree is stored locally and a sync round with a peer found nothing to
exchange, and `{state: "unknown"}` otherwise — never 404 for a full
id; existence checks go through `GET …/objects/:objectId`. A space can
therefore read `synced` while an untouched object still reads
`unknown`.

`syncing` covers this device's own writes and an object it has just
fetched. Other members' changes to an object it already holds never
set it, and a fetched object goes `syncing` → `synced` within one
fetch, so the status never says that another member's changes arrived.

```json
// GET /v1/spaces/:spaceId/sync-status
{ "spaceId":      "spc_…",
  "state":        "syncing",
  "synced":       1,
  "total":        3,
  "networkPeers": 0,
  "localPeers":   1,
  "globalPeers":  0,
  "p2p":          "connected",
  "lastSyncedAt": "0001-01-01T00:00:00Z" }

// GET /v1/spaces/:spaceId/sync-status/objects/:objectId
{ "objectId":   "obj_…",
  "state":      "synced",
  "lastSyncAt": "2026-05-15T12:00:00Z" }
```

The three peer counts are the paths this space is syncing over right
now: `networkPeers` the responsible sync nodes, `localPeers` the
local-network (LAN) peers, `globalPeers` the internet-wide direct peers
(relayed or hole-punched, `30-global-p2p.md`), each with a live
connection. `p2p` summarizes the two direct counts as one state:
`unknown` / `notpossible` (disabled or no usable interface) /
`notconnected` / `connected` / `restricted` (OS denied local-network
access). A space can be `synced` with `networkPeers: 0` when it
converged entirely over the LAN or over the global layer.

The two `/subscribe` endpoints are SSE streams. Wire shape and
lifecycle are documented in `04-events.md` § Sync-status streams —
short version: `event: ready`, then one `event: status` per state
transition (carrying the GET body), `event: lagged {total}` when frames
were dropped (re-GET), and a terminal `event: closed` with the shared
reason set. The account-wide stream sits outside the space group — one
stream covers every known space.

### Devices

The account's device registry — one tech-space row per device (peer),
with per-app install flags and active-instance claims — and the
reader-side election naming at most one active device per app slug.
Account-scoped, outside the space group. Full model and the election
rule: `docs/23-devices.md`.

| Method | Path                           | Purpose                                                    |
|--------|--------------------------------|------------------------------------------------------------|
| GET    | `/v1/devices`                  | `Spaces.ListDevices` → `{devices: [{peerId, name?, os?, version?, apps?, activeClaims?}], active?: {slug: peerId}, self}` |
| POST   | `/v1/devices/query`            | raw windowed snapshot over the `devices` dataset (standard query body) |
| POST   | `/v1/devices/query/subscribe`  | raw windowed live view (SSE, standard frames)              |
| PUT    | `/v1/devices/me`               | `Spaces.SetDevice` — this device's row only: `{name?, apps?}`; `"apps": {"slug": null}` uninstalls → 204 |
| POST   | `/v1/devices/activate`         | `Spaces.ClaimActive` — `{app, peerId?}`; writes this device's claim for `peerId`, or for this device when absent (a self claim also sets `apps.<app>`) → 204 |
| POST   | `/v1/devices/pair`             | start a holder pairing session (`display` or `scan`; owner-only, loopback `Host`) — see `33-pairing.md` |
| GET    | `/v1/devices/pair/:id`         | current holder pairing snapshot (`payload` and `code` cleared once terminal) |
| GET    | `/v1/devices/pair/:id/subscribe` | SSE stream of holder pairing snapshots (`ready`, `snapshot`, `closed` with `session_ended` \| `deauthorized` \| `server_shutdown`; `payload` and `code` omitted) |
| POST   | `/v1/devices/pair/:id/confirm` | approve connected joiner and mint the 6-digit code once (`{code}`) |
| DELETE | `/v1/devices/pair/:id`         | cancel an active holder pairing session (idempotent; no-op once terminal — inspect `GET` after 204 when racing completion) |
| DELETE | `/v1/devices/:peerId`          | `Spaces.DeleteDevice` — prune a row, permanently for that peer id → 204 |

`active` is the election already resolved (`space.ActiveDevice`) —
clients read it instead of reimplementing the rule; `self` is this
server's peer id. Errors: `404 device.not_found` (unknown peer id on
DELETE or `activate`), `409 device.app_not_installed` (`activate` for
a device without the app), `400 device.self_delete` (DELETE of this server's own row),
`409 device.pruned` (`PUT /me` or `activate` after this device's row
was pruned, whatever `peerId` names), `400 request.invalid_field` (bad
slug / non-scalar app value / empty `peerId`),
`400 request.missing_field` (empty update / missing `app`).

### Events

Account-wide, **ephemeral** event bus. Not space data — no SDK/dataset
backing, nothing stored. Full contract in `docs/21-events.md`.

| Method | Path                      | Purpose                                              |
|--------|---------------------------|------------------------------------------------------|
| POST   | `/v1/events`              | publish an event → `{subscribers: n}` (local matches; 0 = nobody listening) |
| GET    | `/v1/events/subscribe`    | filtered SSE — `ready` → `event` per publish → `closed` |

Body: `{type, scope, spaceId?, target?, data?}` — `type` is an open
dotted slug set (`ui.open_space`, `process.progress`, …); `scope` is
`device` / `account` / `space` (`spaceId` required iff `space`);
`sender` is server-stamped and rejected in the body; `data` ≤ 64 KiB.
Subscribe filters via repeatable query params `scope` / `spaceId` /
`type` (exact or `x.*` prefix) / `target` — AND across dimensions, OR
within one. **At-most-once, no snapshot** — a subscriber receives only
events published after it connects (no stale replay on reconnect).
Delivered events carry the server-stamped `sender: {identity, self}`.
`closed` reasons: `server_shutdown`, `deauthorized`, `overflow`. Both
routes sit outside the space group like `/sync-status/subscribe`.
`scope: account | space` ride the SDK pub/sub (tech space / target
space) with refcounted subscribe-side interests; an explicit
`scope=space` subscription must name at least one `spaceId` filter.
Network errors: `events.no_read_key`, `events.too_many_patterns`,
`events.topic_not_owned` (docs/06-errors.md).

### Processes

The process helper over the event bus: long-running operations (agent
runs, index passes) broadcast `process.*` events; the server keeps an
in-memory last-event-wins view with staleness expiry — nothing
persisted, a restart forgets everything. Keyed `(sender.identity,
id)`; cancel is an event addressed at the owner, who emits the
terminal event. Full contract in `docs/22-processes.md`.

| Method | Path                          | Purpose                                                    |
|--------|-------------------------------|------------------------------------------------------------|
| GET    | `/v1/processes`               | live view — `{processes: [...]}`, expired entries swept    |
| POST   | `/v1/processes`               | register `{id, kind, title, scope, spaceId?, target?}` → emits `process.started` |
| POST   | `/v1/processes/:id/progress`  | `{done?, total?, message?}` → `process.progress` (heartbeat: ≤ every 15s; absent fields keep their values, `{}` = pure heartbeat) |
| POST   | `/v1/processes/:id/finish`    | `{status: done\|failed\|cancelled, error?: {code?, message}}` → terminal event (`error` required iff failed) |
| POST   | `/v1/processes/:id/cancel`    | `{identity?}` → `process.cancel` toward the owner (no state change) |

Every POST answers the bus publish reply `{subscribers: n}`.
Progress/finish require the process live under this account's
identity (`404 process.not_found` — re-register after restart or
expiry: running rows expire 45s after the last frame, terminal rows
60s after finishing). Cancel resolves against the whole view; several
same-id publishers answer `409 process.ambiguous`
(`details.identities`). Remote coverage: account-scope processes of
this account's other devices always (standing `ev/process/>`
interest); space-scope processes only while some local subscriber
holds an interest on that space **covering `process.*`** (a stream
filtered to other types doesn't count). No `/processes/subscribe` — watch
raw frames via `GET /v1/events/subscribe?type=process.*`. Routes sit
outside the space group like `/v1/events`.

### Local store

Device-local, non-CRDT any-store collections — query / modifiers /
indexes / aggregation for state that must never sync (scratch sets,
ingest staging, per-device caches). They live inside the SDK's own
`sdk.db` under a name tag (`l_a_<name>` / `l_s_<spaceId>_<name>`).
Local↔synced `$lookup` and `$out`/`$merge` are not supported — sinks
and lookups are local-only. Not a dataset: no type, no schema, no `_ver`, no
subscribe, not search-indexed, and **a space-scoped collection
outlives its space**. Full model + trade-offs: `docs/26-local-store.md`.
Account-scoped routes outside the space group; `409 local.disabled`
when `local.enabled: false`.

| Method | Path                     | Purpose                                                       |
|--------|--------------------------|---------------------------------------------------------------|
| GET    | `/v1/local/meta`         | `{stages, accumulators}` — the pipeline vocabulary any-store accepts |
| GET    | `/v1/local/collections`  | list `?scope=account\|space&spaceId=&count=true` → `{collections: [{scope, spaceId?, name, storageName, count?, indexes}]}` — `count` only with `count=true`: it reads every page of every listed collection |
| PUT    | `/v1/local/collections`  | ensure `{scope, spaceId?, name, indexes?}` → `{collection, created}` (201 created / 200 existed) |
| DELETE | `/v1/local/collections`  | drop `?scope=&spaceId=&name=` → 204 (no space pre-flight: the cleanup path for a gone space) |
| POST   | `/v1/local/insert`       | `{coll, docs: [..]}` → `{ids}` — a missing `id` is minted; existing `id` → `409 local.duplicate_id` |
| POST   | `/v1/local/upsert`       | `{coll, docs: [..]}` → `{ids}` — whole-document replace-or-insert |
| POST   | `/v1/local/update`       | `{coll, id, modifier, upsert?}` → `{modified, record}` — mongo-style `$set`/`$unset`/`$inc`… |
| POST   | `/v1/local/delete`       | `{coll, ids: [..]}` or `{coll, filter}` → `{deleted}` |
| POST   | `/v1/local/get`          | `{coll, id}` → `{record}` |
| POST   | `/v1/local/query`        | `{coll, filter?, sort?, limit?, offset?, includeTotal?, projection?}` → `{records, total?, hasNext?}` |
| POST   | `/v1/local/aggregate`    | `{coll, pipeline, groupLimit?, accumArrayLimit?, memoryLimitBytes?, explain?}` → `{records}` \| `{plan}` \| `{written}` |
| POST   | `/v1/local/indexes`      | `{coll, ensure?: [{name?, fields, unique?, sparse?}], drop?: [name]}` → `{indexes}` |
| GET    | `/v1/local/export`       | `?scope=&spaceId=&names=a,b` → the collections as one file (`application/gzip`: an anyenc value stream, manifest first) |
| POST   | `/v1/local/import`       | body = that file (no body cap) → `{collections: [{scope, spaceId?, name, storageName, count, indexes}]}` |

`coll` is `{scope: "account" | "space", spaceId?, name}`; `name`
matches `^[a-z0-9][a-z0-9_-]{0,63}$`. A space-scoped **write**
(ensure, insert, upsert, update, indexes, a sink target) pre-flights
the space (`404 space.not_found` unknown, `409 space.deleted`
tombstoned); reads, delete, drop, list, export and import do not — an
imported store's collections are readable on a server without their
space. Every op on an
un-ensured collection is `404 local.collection_not_found`; a bad
`coll` is `400 local.bad_name`, a missing document
`404 local.doc_not_found`, a unique-index clash
`409 local.unique_violation`, an aggregation bound
`400 local.limit_exceeded` (full list in `06-errors.md`).
`filter` / `sort` / `modifier` / `pipeline` are the raw any-store
shapes `/query` and `/aggregate` take. Query `limit` defaults to 100
(cap 1000).

**Sinks and lookups name collections by `storageName`** — `$out
"l_a_rollup"`, `$merge {into: "l_s_<spaceId>_x"}`, `$lookup {from:
…}` — and every such name is fenced before any-store parses: anything
outside the local store is `400 local.bad_sink_target`; a sink target
must already exist and passes the space pre-flight (`404
local.collection_not_found` / `space.*` otherwise — a sink never
creates a collection); `$facet` sub-pipelines are walked. A sink
pipeline answers `{written: n}`. `$out`/`$merge` into the aggregated
collection itself, results lacking `id`, and `$lookup from` naming any
collection but the aggregated one are `400 local.bad_pipeline`. A
rejected index on ensure is `400 local.bad_index` and leaves no
collection behind (create + index are one transaction).

**Writes are chunked, 256 docs per transaction** (any-store has one
writer per DB and the CRDT apply path shares it): insert/upsert take
≤ 1000 docs per request (`400 local.too_many_docs`) and a mid-way
failure leaves earlier chunks committed; delete-by-filter collects ids
under one read and removes them in chunks — **not atomic per call**.

**Export / import move named collections between servers as one
file** (`docs/26-local-store.md` § Export and import): `names` needs
a scope (`spaceId` implies `space`), absent `names` = every collection
in scope; no space pre-flight on either side. The export is one
snapshot (one read transaction), resolved before the first byte — a
missing name is `404 local.collection_not_found`, never a cut file.
Import ensures each collection with the file's indexes and upserts
its documents 256 per transaction (idempotent; `400 local.bad_index`
on a clashing index definition); a file that is not an export this
server reads — not gzip, foreign `format`/`version`, a short section,
a document without `id`, an untagged name — is `400 local.bad_export`.

### Push notifications

Mobile push for chat (heart-interoperable; full contract —
model, topic vocabulary, payload shape, settings, config — in
`docs/20-push.md`). Account-scoped routes outside the `:spaceId` group,
behind the `/v1` auth guard. Every route returns `409 push.disabled`
when push is disabled or no push node is configured (`push.enabled` /
`push.peerId` / `push.addrs`).

| Method | Path                        | Purpose                                              |
|--------|-----------------------------|------------------------------------------------------|
| POST   | `/v1/push/token`            | register this device's mobile push token             |
| GET    | `/v1/push/token`            | local registration state (no push-node round trip)   |
| DELETE | `/v1/push/token`            | revoke this device's token                           |
| GET    | `/v1/push/subscriptions`    | the account's server-held topic set                  |

```json
// POST /v1/push/token → 204
{ "platform": "android", "token": "<opaque FCM/APNs token>" }

// GET /v1/push/token
{ "registered": true, "platform": "android" }

// GET /v1/push/subscriptions
{ "subscriptions": [
    { "spaceKey": "<base58 space push pubkey>", "topic": "chats" },
    { "spaceKey": "<base58 space push pubkey>", "topic": "<identity>" } ] }
```

- `platform` is `ios | android` — the push server's platform enum has
  no desktop entry, so desktop/headless servers are **send-only**; the
  token endpoints back the mobile shells embedding `any.aar` / the
  xcframework. Re-POST on token rotation; DELETE on logout.
- The token persist is durable and local
  (`<account-dir>/push-token.json`); a transient forward failure is
  retried in the background, so a slow push node never fails the POST.
  DELETE removes the local file even when the node is unreachable.
- `spaceKey` is the base58 space push **public key** (the push server's
  space identifier), not a spaceId; rows come back unsigned (signatures
  can't round-trip — the server never returns them).

Notification *sending* has no endpoint: it's a sender-scoped side
effect of the chat write handlers (send / mention-adding edit / read),
async and best-effort. Who-gets-what is controlled by the two `notifyMode` knobs
(§ Per-space settings + the `chat.notifyMode` property,
`docs/20-push.md` § Settings).

### Debug (diagnostic)

| Method | Path                                                 | Purpose                                |
|--------|------------------------------------------------------|----------------------------------------|
| GET    | `/v1/spaces/:spaceId/debug`                          | `Space.Debug().Space()`                |
| GET    | `/v1/spaces/:spaceId/debug/objects/:objectId`        | `Space.Debug().Object`                 |
| GET    | `/v1/debug/p2p`                                       | `SDK.P2PStatus()` — account-wide direct-layer snapshot (LAN + global) |

**Diagnostic only — not a stable interface**: fields may grow or move
with the SDK's `DebugAPI`. Production UI uses `/sync-status`.

`GET /v1/debug/p2p` returns both direct layers in one snapshot: this
device's own peer id, listener state and discovery possibility, every
discovered LAN peer at the top level, and the internet-wide layer under
`global`. Account-scoped (no `:spaceId`), so it sits outside the space
group. `spaceIds` is the SHARED set only — the space exchange proves
membership per space and reveals nothing else, so a stranger on the LAN
shows up (if it runs any-sync p2p) with an empty list. A freshly joined
space appears once the joiner's ACL read key has synced in — normally
within seconds of the join being approved.

`global.ticket` is what this device publishes for others to dial, empty
until the relay session is up, and relay-only by construction: it never
carries this device's addresses. `global.peers` are the peers known
through records — space rows and the account record — each with the
`sources` that know it, its `lastSeen` and the `tier` derived from it
(`active` / `stale` / `dormant`), which sets how often it is dialed. A
peer in the `disabled` tier, silent for 30 days, is left out of the
list entirely. `global.account` is the pkarr record through which this
account's own devices find each other; `enabled: false` there means no
pkarr relay is configured and own devices are found only through the
spaces they share. See `30-global-p2p.md`.

```json
{
  "peerId":          "12D3Koo…",
  "enabled":         true,
  "listenerStarted": true,
  "port":            56187,
  "possibility":     "possible",
  "state":           "connected",
  "localDiscovery":  true,
  "peers": [
    { "peerId":    "12D3Koo…",
      "spaceIds":  ["spc_…"],
      "connected": true }
  ],
  "global": {
    "enabled":        true,
    "endpointId":     "3d0c7d61…",
    "ticket":         "endpoint…",
    "homeRelay":      "https://relay-de-1.anytype.io./",
    "relayConnected": true,
    "peers": [
      { "peerId":    "12D3Koo…",
        "spaceIds":  ["spc_…"],
        "connected": true,
        "sources":   ["account", "global"],
        "lastSeen":  "2026-05-15T12:00:00Z",
        "tier":      "active" }
    ],
    "account": {
      "enabled":       true,
      "relays":        ["pkarr-fr-1.anytype.io", "pkarr-de-1.anytype.io"],
      "devices":       2,
      "ownEntry":      true,
      "lastResolved":  "2026-05-15T12:00:00Z",
      "lastPublished": "2026-05-15T12:00:00Z"
    }
  }
}
```

`GET /v1/spaces/:spaceId/debug` returns the per-space outbound
headsync counters since boot (in-memory; resets on every server
restart). `peers` is `[]` until at least one diff round has run
against a responsible node.

```json
{
  "spaceId": "spc_…",
  "peers": [
    { "peerId":     "12D3Koo…",
      "lastSyncAt": "2026-05-15T12:00:00Z",
      "new":        2,
      "changed":    5,
      "lastErr":    "" }
  ]
}
```

`GET /v1/spaces/:spaceId/debug/objects/:objectId` returns a joint-
consistent snapshot of one object's tree + sync state. The read
locks the object tree and walks every change — on a million-change
tree this can block local writes for a noticeable pause. **Not for
high-frequency polling.** First touch of a never-loaded object also
triggers a cold-restore.

```json
{
  "objectId":        "obj_…",
  "syncState":       "syncing",
  "pending":         ["head_a"],
  "lastSyncAt":      "2026-05-15T12:00:00Z",
  "heads":           ["head_a"],
  "headsCount":      1,
  "branchCount":     0,
  "treeLen":         3,
  "snapshots":       1,
  "latestVersionId": "01HX…",
  "maxAddSeq":       17
}
```

`syncState` is one of `unknown` / `offline` / `syncing` / `synced` /
`error`. `latestVersionId` is empty for root-only / transient cold-
restore states and is local to this peer — `VersionIds` are not
comparable across peers. `maxAddSeq` is the controller's
delivery-order watermark, surfaced as a sanity check against tree
length — it is not a cross-peer primitive.

### Local discovery

| Method | Path                    | Purpose                                                  |
|--------|-------------------------|----------------------------------------------------------|
| GET    | `/v1/local-discovery`   | Whether this device announces and browses on the LAN     |
| PUT    | `/v1/local-discovery`   | Switch mDNS announce and browse on or off, no restart    |

`PUT /v1/local-discovery` takes `{"enabled": bool}` and answers with the
resulting state, which is `false` whatever was asked while `p2p.enabled`
is off. On a managed server it needs the control token, like the other
host-owned operations. `false` stops mDNS announce and browse within seconds
and keeps them stopped; `true` starts them at once. The QUIC listener
stays up, already-known LAN peers stay connected, and the global p2p
layer is untouched. `GET /v1/debug/p2p` shows the switch as
`localDiscovery`, with `possibility` reading `disabled` while it is off.

Both routes work **before `POST /v1/auth`**, unlike the rest of `/v1`:
the host states the answer first, and every engine boot starts
discovery in that state, so nothing is sent on the LAN before the host
allows it. That is the point for a macOS shell: the Local Network
prompt fires on the first multicast send, the SDK cannot see a refused
permission (the packets are silently dropped), and only the shell knows
what the user answered.

Two causes collapse into this one switch: the OS refused the
permission, and the user turned LAN discovery off. The server does not
distinguish them; the client knows which one applies.

Held for the process lifetime, across logout and account switches, not
across a restart: a host restates it after every start. `enabled` is
required; an absent value is `400 request.missing_field`, never a
silent off. The start value
comes from `p2p.localDiscovery` in the config (`docs/05-config.md`),
which resolves to off for a managed server on macOS and on elsewhere.
An embedded host with the same prompt (iOS) passes the value in
`embedded.Options.LocalDiscovery` instead: with an account on disk its
server boots before the listener is up, so no PUT could precede it.
Distinct from `p2p.enabled`, which is fixed at boot and additionally
keeps the QUIC listener down.

## Middleware

- `middleware.Recover` — catch panics, log the stack, return 500.
- `middleware.RequestID` — generate an id per request for the logs.
- **Server-Timing**: every response carries `Server-Timing: app;dur=<ms>`,
  the time from the request reaching the server to its response
  headers, in milliseconds. For a JSON body that includes encoding it;
  for a stream (SSE, file content) it is the time to the first byte.
- **Logger middleware** wired to `any-sync/app/logger` — one line per
  request (path, status, duration).
- `middleware.BodyLimit("1M")` — reject bodies over 1 MB (1,000,000
  bytes), except the routes whose raw body streams into the SDK or the local store: file
  attach (§ Files), the avatar upload (§ Account, capped by the SDK)
  and the local-store import.
- **JSON body check**: on every other `/v1` route, a `POST`, `PUT`,
  `PATCH` or `DELETE` body that is not `application/json` answers `415
  request.unsupported_media_type`, ahead of the unauthorized guard. A web
  page can send the other types without a preflight, so this also keeps
  them away from the handlers. An empty POST and the raw routes stay
  reachable that way.
- **Token check** (`32-local-auth.md`): every request, `/v1` or not, by
  the route's rule, after CORS and ahead of the JSON body check and the
  engine gate. `401 token.invalid`, or `401 auth.required` for a token it
  does not know while no account is open; `403 token.forbidden`, `403
  control.forbidden`. Three `GET` routes take a file link, `?sig=`, in place
  of a token. With tokens required, a `Host` check runs before
  CORS (`403 request.foreign_host`); while they are optional, only the routes
  of `32-local-auth.md` § Requiring tokens have it.
- **Unauthorized guard + engine gate** (§ Auth): `401 auth.required`
  on every route except `/v1/health`, `/v1/shutdown`, `/v1/tokens`,
  `/v1/openapi.json`, `/v1/local-discovery`, `/v1/auth`,
  `/v1/auth/derive` and `/v1/auth/pair*` until an account is booted — it
  gates server state, not the caller.
- **Tech-space guard**: a per-space route naming the tech space that is
  not on its allowlist answers `405 space.unsupported` (§ Bundles →
  Tech-space bundles).

No rate limiting. CORS: a fixed allowlist for the desktop-shell webview
origins (`tauri://localhost`, `http://tauri.localhost`, and the Vite dev
origins `http://localhost:5173` / `http://127.0.0.1:5173`), with
`Content-Type`, `Accept`, `Range`, `Authorization` and
`X-Any-Control-Token` as allowed headers, and `Retry-After` exposed to
them on a reply; requests without an Origin header are untouched. A
preflight carries no token and is answered before the token check.

## Pagination

A list GET returns the whole list, unless its section gives it a
`limit`. Version history and `…/read-state/unread` page with an opaque
`cursor`; query reads follow `08-clients.md` § 3.

## Idempotency

A POST write is **not** idempotent unless its section says so — each
call produces a new DAG change, and there is no `Idempotency-Key`
header. The documented exceptions converge on state rather than
replaying a change: bundle ensure, catalog setup, setting the type and
filing under a collection, the 1-1 route, and `POST /v1/spaces/:spaceId/upsert`
(§ Upsert records), where the caller-supplied record id is the
idempotency key and an identical re-run emits no change.
