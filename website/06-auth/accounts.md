---
title: Accounts
description: Create an account or log in to one with its mnemonic, authorize a running server over HTTP, and lay out several accounts in one data dir.
order: 10
---
# Accounts

An account is derived from a twelve-word BIP-39 mnemonic. The same phrase always yields the same account id, while each machine that restores it mints its own device key — that is how a second device joins without cloning the first.

## Mnemonic ⇒ account id

```
mnemonic + index  ──►  account key  ──►  account id
```

The derivation `index` defaults to **1**, the `any` account index. Index 0 is reserved for accounts derived by anytype, so one phrase can serve both products with two distinct accounts. Restoring an anytype-derived account needs an explicit index 0.

> **Note.** The mnemonic is the only recovery path. `any` never stores it; it is printed once at generation and never again. Back it up before writing data you care about.

## First run: `any init`

```bash
any init                                  # create a fresh account, print the mnemonic once
any init --mnemonic-stdin < phrase.txt    # log in to an existing account (fresh device key)
any init --mnemonic "w1 … w12" --index 0  # log in to an anytype-derived account
any init --new                            # force an additional fresh account
```

| Flag | Effect |
|------|--------|
| *(none)* | generate a fresh account under `<root>/<accountId>/`; a no-op that lists accounts when any already exist |
| `--mnemonic`, `--mnemonic-stdin` | authorize an existing account; prefer stdin so the phrase stays out of shell history |
| `--index N` | derivation index for `--mnemonic`; default 1 |
| `--new` | create an additional account even when one exists |

Logging in writes a new `wallet.key` with a **freshly generated device key**. Never copy `wallet.key` between machines: that clones the device key, the two peers then present one network identity, and realtime sync between them breaks.

## Create or log in

Creating an account and logging in to one are different paths.

**Create** (`any init`, `POST /v1/auth {}`) works with no network. The account is open at once: create spaces, set them up, and everything syncs when the network returns.

**Log in** (`any init --mnemonic`, `POST /v1/auth {"mnemonic": …}` or `{"accountKey": …}` on a device that holds nothing of the account) means the account exists elsewhere, so the server keeps it closed until its list of spaces has synced once — from a sync node, or from another device of the account reached directly. Until then:

- `GET /v1/auth` reads `authorized: false` and carries a `login` object naming the account and what it can sync from; `GET /v1/health` carries it too.
- every other route answers `503 auth.login_pending`, except the [revert of a pending deletion](#deleting-the-account-from-the-network) and `POST /v1/account/access-code`.
- nothing works on the account yet: no device registration, no push subscription, no indexing.

```json
{ "revision": "…", "authorized": false,
  "login": { "accountId": "A8g1…", "sync": "offline",
             "networkPeers": 0, "localPeers": 0, "globalPeers": 0 } }
```

`sync: "offline"` means nothing to sync from is connected, so the wait cannot end yet; `sync: "plan_required"` ends on its own when the account's space list already exists on a sync node, while without a grant a phrase login whose tech space is absent on sync nodes waits in `plan_required` until a direct P2P peer syncs it, an access code is redeemed via `POST /v1/account/access-code` (opening with whatever spaces the network/account holds), or `DELETE /v1/auth/login` cancels. With no network it does not end, and it survives a restart: a login cut off before its first sync waits again on the next start. Once the sync has happened the account dir records it (`login.json`), and every later start is immediate, offline too. `any init --mnemonic` prints `"loginPending": true` when the next `any run` will wait.

To show the wait, read `GET /v1/auth`, then repeat `GET /v1/auth?wait=<revision>` with the `revision` of the last reply. It answers as soon as `authorized`, `accountId` or `login` changes — at once for a revision the server does not hold, after a restart too — and after 25 s with the same reply otherwise, so set the read timeout above that.

```bash
rev=$(curl -s http://127.0.0.1:2046/v1/auth | jq -r .revision)
curl -s "http://127.0.0.1:2046/v1/auth?wait=$rev"   # answers once the auth state changes
```

A client shows this as "waiting for sync" while `login` is reported, rather than opening before the space list has had its first sync (redeeming an access code on an account with nothing on the network opens once that new empty space list pushes). A phrase or `accountKey` on a device that already holds the account opens at once, like `accountId`.

## Who owns the server: `--mode`

`any run --mode standalone` (the default) is **the user's** server: keys live in `wallet.key`, the account resolves from the data dir, and logout or HTTP shutdown are refused — stop it with `any stop` or Ctrl-C. `any run --mode managed` is **a host's** server (the desktop shell, a mobile app): it never resolves an account from disk, the host supplies the recovery phrase or 32-byte `accountKey` over `POST /v1/auth` on every launch and the account key never touches disk, and sign-out, account switching and `POST /v1/shutdown` are accepted behind a **control token** only the host holds. A CLI-spawned managed server prints the token as the second stdout line (`CONTROL_TOKEN <hex>`, after `LISTENING <addr>`); an in-process host passes its own. The token travels as the `X-Any-Control-Token` header; without it those calls answer `403 control.forbidden`.

The mode is fixed at launch and cannot be changed over HTTP. Clients never branch on it directly: `GET /v1/auth` reports what the server accepts as `capabilities` bits.

A managed login carries the account key only. The device key — what the peerId derives from — is minted once per account at `<root>/<accountId>/device.key` and reused on every later login, so logging in on every app launch does not register a new device each time.

## Authorizing over HTTP: `/v1/auth`

`any run` does not create wallets. When no account resolves from the data dir — a fresh root, several accounts and no `--account` / `ANY_ACCOUNT` selector, or any managed server — the server starts **unauthorized**. Every `/v1` route except `/v1/health`, `/v1/shutdown`, `/v1/openapi.json`, `/v1/auth`, `/v1/auth/derive`, `/v1/auth/pair*`, `/v1/tokens` and `/v1/local-discovery` returns `401 auth.required`.

```bash
curl -s http://127.0.0.1:2046/v1/auth
```

```json
{ "revision": "…", "authorized": false,
  "mode": "standalone",
  "capabilities": { "deauthorize": false, "switchAccount": false, "shutdown": false, "pair": true },
  "accounts": [ { "id": "A8tR…", "default": true }, { "id": "A8g1…" } ] }
```

A managed server reports `deauthorize`, `switchAccount` and `shutdown` `true` (`pair` reflects whether pairing-compatible relays are enabled — see [Device pairing](pairing.html)) and an empty `accounts` list — it holds no keys, so the client owns the account list.

`POST /v1/auth` boots the engine in place — no restart. `mnemonic`, `accountKey` (base64-encoded 32-byte Ed25519 account seed from [Device pairing](pairing.html) or `POST /v1/auth/derive`), and `accountId` are mutually exclusive:

```bash
# create
curl -s -X POST http://127.0.0.1:2046/v1/auth -H 'Content-Type: application/json' -d '{}'
# log in at index 1 (device key freshly generated)
curl -s -X POST http://127.0.0.1:2046/v1/auth -H 'Content-Type: application/json' -d '{"mnemonic": "w1 … w12"}'
# log in to an anytype-derived account
curl -s -X POST http://127.0.0.1:2046/v1/auth -H 'Content-Type: application/json' -d '{"mnemonic": "w1 … w12", "index": 0}'
# log in with a 32-byte account seed (standalone writes a seed-only wallet; managed holds it in memory)
curl -s -X POST http://127.0.0.1:2046/v1/auth -H 'Content-Type: application/json' -d '{"accountKey": "<base64 32B seed>"}'
# select a wallet already on disk (standalone only)
curl -s -X POST http://127.0.0.1:2046/v1/auth -H 'Content-Type: application/json' -d '{"accountId": "A8g1…"}'
# managed: switch to another account in place
curl -s -X POST http://127.0.0.1:2046/v1/auth -H "X-Any-Control-Token: $TOKEN" \
     -H 'Content-Type: application/json' -d '{"mnemonic": "w1 … w12", "replace": true}'
```

```json
{ "accountId": "A8g1…",
  "created": true,
  "mnemonic": "w1 … w12" }
```

`created` reports that the account had no local state before this call. `mnemonic` is present **only** when the server generated it. A reply that carries `login` is a login that still waits for its first sync (above): the account is not open yet. `index` is valid only together with `mnemonic`; a selected account's index is baked into its wallet.

While an account is running, the reply follows the account the request derives to without booting a new engine:

| | `{}` | same account | different account |
|---|---|---|---|
| standalone | `409 auth.already_authorized` | `200 {"alreadyAuthorized": true}` (verifies on-disk `wallet.key`) | `403 auth.not_managed` |
| managed | `409 auth.already_authorized` | `200 {"alreadyAuthorized": true}` | `409 auth.account_mismatch`, or a switch with `"replace": true` |

On a managed server the same account is always a no-op — a retry never drops your streams. On a standalone server, same-account `POST /v1/auth` reopens and verifies `wallet.key` on disk: a matching `mnemonic` upgrades a seed-only wallet in place while keeping its device key, while a missing, foreign, corrupt, or unwritable `wallet.key` refuses (`404 auth.account_not_found` for `accountId` when missing, `409 auth.mnemonic_mismatch` / `auth.account_key_mismatch` for another account's wallet, `507 storage.no_space` when disk space is exhausted, `500 internal` when missing on a credential post, damaged, or read-only on upgrade). `alreadyAuthorized` on a mnemonic request confirms the phrase you hold belongs to the running account (an `accountId` request confirms only the id). A refusal never echoes the account a rejected phrase derives to. A switch ends every open stream with `closed{"reason": "deauthorized"}`; if the new account fails to boot after the teardown the server is left unauthorized — re-read `GET /v1/auth`.

`DELETE /v1/auth` (managed, control token) signs out in place: the engine is torn down, streams end with `deauthorized`, and the server stays up unauthorized. Delete the stored phrase too, or the account is not actually signed out on that device.

`DELETE /v1/auth/login` cancels a login that still waits for its first sync, in either mode (a managed server needs the control token). The server ends the login and removes what it made on this device: the account dir with its keys, data and state. The login never opened, so nothing is lost; the server stays up unauthorized and the same phrase is a login from nothing again. Call it while `GET /v1/auth` reports `login`: with no account running it answers `204` and removes nothing. An account that is open is never discarded: the call answers `409 auth.already_authorized`.

CLI equivalents:

```bash
any auth login                            # create
any auth login --mnemonic-stdin           # log in
any auth login --account A8g1…            # select (standalone)
ANY_CONTROL_TOKEN=… any auth login --mnemonic-stdin --replace   # switch (managed)
ANY_CONTROL_TOKEN=… any auth logout       # DELETE /v1/auth (managed)
any auth discard                          # DELETE /v1/auth/login: cancel a login that waits for its first sync
any auth status                           # GET /v1/auth
```

Pass the control token through `ANY_CONTROL_TOKEN`; `--control-token` exists too, but a flag value is visible in the process list.

If the engine fails to boot after this call created the account dir, the half-created dir is removed so a retry starts clean instead of auto-selecting an un-backed account.

| Status | Code | When |
|--------|------|------|
| 400 | `auth.bad_mnemonic` | phrase fails BIP-39 validation |
| 400 | `auth.bad_account_key` | `accountKey` is not valid base64 of a 32-byte Ed25519 seed |
| 400 | `request.invalid_field` | `mnemonic` / `accountKey` / `accountId` combined, an empty or null credential field with no other credential (companion empty/null values are ignored when one non-empty credential is supplied), `index` without `mnemonic`, `replace` without a credential, or `accountId` on a managed server |
| 403 | `control.forbidden` | managed server, control token missing or wrong |
| 403 | `auth.not_managed` | standalone server: a different account, or `DELETE` |
| 404 | `auth.account_not_found` | `accountId` has no local wallet |
| 409 | `auth.account_in_use` | another process holds that account's instance lock, or a request of its previous session in this process still holds its resources |
| 409 | `auth.account_mismatch` | managed server runs another account; pass `replace: true` to switch |
| 409 | `auth.mnemonic_mismatch` | the wallet on disk disagrees with the supplied phrase / index |
| 409 | `auth.account_key_mismatch` | the wallet on disk disagrees with the supplied `accountKey` |
| 409 | `auth.already_authorized` | `{}` while an account runs — a fresh account is never minted in place |
| 400 | `auth.passkey_required` | encrypted wallet with a missing or wrong passkey; the passkey comes from the configured env var, never the body |
| 409 | `sdk.crdt_version_newer` | the account's data was written by a newer release; upgrade before opening it |
| 409 | `auth.network_mismatch` | the account's data belongs to a different any-sync network than the server's config (`details.pinned`, `details.configured`); start the server with that network's nodeconf, one data root per network |
| 500 | `auth.device_key_corrupt` | managed: the cached `device.key` is unreadable; remove it to mint a new device identity (this install then registers as a new peer) |
| 500 | `auth.network_pin_corrupt` | the account's `network.json` is unreadable; it is never rewritten from config — remove it and start on the account's network |
| 500 | `sdk.store_corrupt` | the account's SDK store `sdk.db` has a broken header or a page that fails its checksum while opening (in the quick check on a dirty open or a later read); it is never repaired in place — remove `sdk.db` and the files named after it from the account's `sdk/` dir and boot again: the SDK replays the synced trees into a fresh one; what lived only in `sdk.db` is lost: the local store, local-scope values and the files bookkeeping (durable files download again, files not yet durable are gone) |
| 503 | `server.shutting_down` | server is shutting down |
| 507 | `storage.no_space` | the device has no disk space left — the account dir, the device key or a store could not be written; free space and retry |

## Deleting the account from the network

`POST /v1/account/deletion` asks the any-sync coordinator to delete the account. The coordinator moves every space the account owns into pending deletion and answers the date it deletes them. The network sets the period.

```bash
curl -s -X POST http://127.0.0.1:2046/v1/account/deletion      # any account delete --yes
```

```json
{ "state": "pending",
  "deleteAt": "2026-09-19T17:06:40Z",
  "fetchedAt": "2026-08-20T17:06:40Z" }
```

The request changes nothing on the device and does not sign out. Local reads and writes keep working. While the deletion is pending, sync of the spaces the account owns is not guaranteed: the coordinator refuses their ACL changes (`409 acl.space_deleted`) and the registration of new spaces, and a sync node refuses a pending space it has to load. A space a node already holds in memory keeps syncing. Spaces the account only joined are not touched.

`DELETE /v1/account/deletion` cancels the request while it is pending. A space a node had refused, or one created meanwhile, syncs again within about a minute:

```bash
curl -s -X DELETE http://127.0.0.1:2046/v1/account/deletion    # any account revert-deletion
```

```json
{ "state": "active", "fetchedAt": "2026-08-21T09:12:03Z" }
```

A [child space](../collaboration/child-spaces.html#a-refused-child) created meanwhile under an organization the account owns is the exception: it reads `refusal: "parent_deleted"` and stays refused after the revert until `POST /v1/spaces/:spaceId/retry-push` on a device that holds it.

After `deleteAt` the coordinator deletes the spaces and the state reads `deleted`. The server then offloads them on every device that still holds them, the devices of other members included. The account's derived spaces and its tech space stay on a device until the host removes the account dir.

`GET /v1/account` carries the state as `deletion`. It is the coordinator's last answer, stored in the device's database: the server reads it at boot, every five minutes, and on a request or a revert. So the route answers offline and never waits for the network. `deletion` is missing while the coordinator has never answered on this device. A change, from this device or another one of the account, publishes a device-scope `account.deletion` [event](../realtime/event-bus.html).

A device that kept only the account key can still cancel the deletion. Its [login](#create-or-log-in) ends once a sync node serves the account's tech space, and a node may refuse an account whose deletion is pending. So the device reads the state in one of two places:

- **The login waits.** `GET /v1/auth` reports the state as `login.deletion`, and `DELETE /v1/account/deletion` answers during the wait: the revert needs the account key and the coordinator, not the account's data. After the revert the login ends on its own.
- **The login ends.** The account opens and `GET /v1/account` carries `deletion.state: "pending"`.

```bash
any auth login --mnemonic-stdin < phrase.txt
curl -s http://127.0.0.1:2046/v1/auth           # waiting: "login": { …, "deletion": { "state": "pending", … } }
any account revert-deletion                     # 200 { "state": "active", … }, waiting or open
curl -s http://127.0.0.1:2046/v1/auth           # "authorized": true once the tech space has synced
```

| Status | Code | When |
|---|---|---|
| 403 | `control.forbidden` | a managed server, without the control token |
| 409 | `account.deletion_pending` | a request while one is pending |
| 409 | `account.deletion_not_pending` | a revert with none pending |
| 409 | `account.deleted` | either, once the network has deleted the data |
| 409 | `account.not_on_network` | either, for an account the coordinator has never registered |
| 409 | `space.has_children` | a request while a space the account owns holds a [child space](../collaboration/child-spaces.html#deleting) of another account; nothing is changed. Delete those children, or hand their organizations to another owner, then ask again. The account's own children are deleted with it |
| 503 | `account.network_unavailable` | the coordinator did not complete the call; the server answers within about a minute. The coordinator may still have taken the call, so read the state before retrying: `deletion` on `GET /v1/account`, or `login.deletion` while a login waits |

> **Why it matters.** On a hosted backend "delete my account" removes rows the provider holds. Here the data lives on the account's devices and, encrypted, on the sync nodes. The request reaches only the network: the account dir on a device stays until its host removes it.

## One server, one account

A process serves one account at a time. A managed server's host switches in place (`replace`) or signs out (`DELETE /v1/auth`); a standalone server refuses both — stop it and start with `--account <id>`, or let `POST /v1/auth` pick on an unauthorized server. Two accounts at once means two `any run` processes on different ports; they may share one data-dir root because every account dir carries its own instance lock.

## Data dir layout

The data dir is a root that can hold several accounts:

```
<root>/                     # default ~/.any
├── config.yaml
├── models/                 # embedder model cache, shared by all accounts
├── wallet.key              # legacy flat layout = the DEFAULT account
├── server.lock server.pid  #   (its sdk/ and index/ sit directly at the root)
└── <accountId>/
    ├── wallet.key          # standalone: the wallet, mode 0600
    ├── device.key          # managed: the cached device key, mode 0600 — never copy it
    ├── server.lock         # per-account single-instance lock (OS file lock)
    ├── server.pid          # holder's pid, for error messages only
    ├── server.addr         # holder's bound address, read by the CLI
    ├── sdk/                # any-store databases, owned by the SDK
    ├── files/              # file content, owned by the SDK
    └── index/              # local search index
```

Account selection at boot (standalone): `auth.walletPath` / `--wallet` → that wallet; `account:` / `ANY_ACCOUNT` / `--account` → `<root>/<id>/`; otherwise a root `wallet.key` is the default, else a sole `<root>/<id>/` dir, else no account. A managed server selects nothing — the host states the account on every launch. Data lives under `<root>/<accountId>/` in both modes, so the same account reached under either custody finds its existing data; the legacy flat-root account is standalone-only. `GET /v1/health` reports the booted account in `account` (`""` while unauthorized).

> **Why it matters.** Because the account is a key and the data dir is just files, there is nothing to migrate between hosting providers and nothing a provider can lock: restoring is "type twelve words on a new machine", and every space the account belongs to syncs back down from the network.

See also [Devices](devices.html) for what the fresh device key registers, and the [operations data-dir page](../operations/data-dir.html) for what is safe to delete.
