# 33 — Device pairing

Relay-only device pairing transfers an existing account's 32-byte Ed25519
account seed from an already-authorized **holder** device to an unauthorized
(or switching managed) **joiner** device over an ephemeral `go-iroh` QUIC
tunnel authenticated with a 6-digit verification code (CPace PAKE over
`ristretto255`). The BIP-39 mnemonic is never transferred and is not required
on the holder, so a device that paired with a seed can pair further devices.

## Roles and directions

Every pairing session has one **holder** (an authorized server, `/v1/devices/pair`)
and one **joiner** (`/v1/auth/pair`). Either side may display or scan the
pairing token (`ANYPAIR1…`):

- **Joiner displays, holder scans** (default for CLI `any auth pair` +
  `any devices pair`): the joiner prints a QR code and `ANYPAIR1` token on
  stderr; the holder scans or pastes the token.
- **Holder displays, joiner scans** (`any devices pair --display` +
  `any auth pair --scan`): the holder displays the QR/token; the joiner scans
  or pastes it.

The `ANYPAIR1` token encodes the protocol version, the displayer's role
(`joiner` or `holder`), an ephemeral iroh endpoint id, a 16-byte tunnel
authentication secret, and the displayer's relay URL in uppercase Base32
(QR Alphanumeric compatible). Treat the token as a short-lived secret. A
scanner accepts only tokens from the opposite role (`pair.wrong_role`)
whose relay URL matches one of the scanner's configured
`p2p.global.relayUrls` (`pair.bad_payload`).

## Protocol flow

1. **Relay-only tunnel.** Both sides open ephemeral, relay-only iroh endpoints
   (no local IP addresses advertised, no hole punching) and connect over the
   shared relay under ALPN `anysync-pair/1`.
2. **Device approval (holder).** The joiner sends its self-reported device
   metadata (`name`, `os`, `version`). The holder moves to `awaiting_approval`
   and displays the metadata clearly marked as self-reported. Clients should
   gate holder approval behind OS device unlock (biometric/passcode). When the
   user approves (`POST /v1/devices/pair/:id/confirm`), the holder generates a
   6-digit verification code and enters `awaiting_code`.
3. **PAKE authentication (joiner).** The joiner reaches `awaiting_code` and
   submits the 6-digit code (`POST /v1/auth/pair/:id/code`). Both sides run
   CPace over `ristretto255` bound to the session transcript; after PAKE
   succeeds the holder enters `awaiting_accept`. A wrong code aborts the
   session (`pair.wrong_code`) and counts toward the holder's wrong-code
   cooldown (3 failures in 10 minutes → 60 s `429 pair.cooldown` with
   `Retry-After`, enforced on `POST /v1/devices/pair`).
4. **Signed account offer (joiner).** After PAKE succeeds, the holder sends a
   signed offer carrying `accountId`, `accountName`, and `networkId`. The
   joiner verifies the Ed25519 signature against `accountId`, checks
   `networkId` against the server's configured network and any existing
   `network.json` pin (`pair.network_mismatch`), and enters `offered`.
5. **Offer confirmation and key grant.** Once the joiner confirms the offer
   (`POST /v1/auth/pair/:id/confirm`), the holder seals the 32-byte account
   seed, marks `keySent: true` right before writing the grant onto the tunnel
   (so a refused key read leaves `keySent: false`; once written, the grant is
   irreversible), and waits for boot confirmation:
   - **Standalone joiner:** the server automatically persists a seed-only
     `wallet.key` (with a fresh device key, never a mnemonic), persists the
     sanitized `deviceName` in `login.json` until device registration
     succeeds (clearing it once registered), boots the engine in place
     (entering `login_pending` until the tech space syncs over sync nodes or
     P2P), and sends the new `peerId` back to the holder so both sides reach
     `completed`. Treat `peerId` in the completed snapshot as peer-reported
     until the account's device registry syncs.
   - **Managed joiner:** the server pauses in `granted`. The host claims the
     seed once via `POST /v1/auth/pair/:id/claim` (`{accountId, accountKey}`),
     persists `accountKey` in its own keystore, and boots the account with
     `POST /v1/auth {"accountKey": "…", "replace": …}`. Booting the claimed
     account (including an idempotent `alreadyAuthorized: true` response)
     automatically completes the pairing session and reports `peerId` to the
     holder.

## Seed-backed wallets and `accountKey`

- **`POST /v1/auth {"accountKey": "<base64-32-byte-seed>"}`** authorizes an
  account from its 32-byte Ed25519 seed (standalone writes a seed-only
  `wallet.key`; managed holds the seed in memory and caches `device.key`).
  `accountKey`, `mnemonic`, and `accountId` are mutually exclusive, and
  `index` applies only to `mnemonic`.
- **In-place mnemonic upgrade (standalone):** posting a `mnemonic` (and
  optional `index`) whose derived account matches a seed-only `wallet.key` —
  including on a running standalone server (`alreadyAuthorized: true`) —
  upgrades `wallet.key` in place, tightening permissions to `0600` and
  preserving `deviceKey` (same `peerId`), passkey encryption, and symlinks. A
  refused upgrade leaves `wallet.key` usable as-is; if `wallet.key` itself is
  damaged, stop the server if it is running, delete `wallet.key`, and log in
  with the recovery phrase — or pair the device again if it has no phrase —
  which mints a fresh device key.
- **`POST /v1/auth/derive {"mnemonic": "…", "index"?: N}`** derives
  `{accountId, accountKey}` from a BIP-39 phrase without touching disk or
  booting an engine, so a managed host can migrate from storing a phrase to
  storing a 32-byte seed.

## Relay enablement

See `30-global-p2p.md` § Relay-only device pairing for the full enablement
rule and mobile options. `GET /v1/auth` surfaces the result in
`capabilities.pair` (`409 pair.disabled` on start when false).

## HTTP and SSE surface

Every `/v1/auth/pair/*`, `/v1/devices/pair/*`, and `/v1/auth/derive` route is
an **owner's operation** (`32-local-auth.md`): it requires the owner's
credential (`X-Any-Control-Token` on managed servers, where app tokens and
limited keys receive `403 control.forbidden`; server token or none while
optional on standalone servers, where app tokens and limited keys receive
`403 token.forbidden`) and enforces a loopback `Host` header unconditionally
(`403 request.foreign_host`).

### Joiner routes (`/v1/auth/pair`)

Available while unauthorized on standalone servers (refused with
`409 auth.already_authorized` once authorized) and in any auth state on
managed servers.

| Method | Path | Body / response |
|--------|------|-----------------|
| POST | `/v1/auth/pair` | `{mode: "display"\|"scan", payload?, deviceName?}` → 201 `{pairingId, mode, payload?, expiresAt}` |
| GET | `/v1/auth/pair/:id` | → `AuthPairSnapshot` (`payload` included while active, cleared once terminal) |
| GET | `/v1/auth/pair/:id/subscribe` | SSE: `ready`, `snapshot` (`AuthPairSnapshot`, `payload` omitted), `closed` (`session_ended` \| `server_shutdown`) |
| POST | `/v1/auth/pair/:id/code` | `{code: "000000"}` → 204 |
| POST | `/v1/auth/pair/:id/confirm` | — → 204 (accepts the signed offer) |
| POST | `/v1/auth/pair/:id/claim` | — → `{accountId, accountKey}` (managed only — `403 auth.not_managed` on standalone; once in `granted`, `409 pair.already_claimed` on repeat) |
| DELETE | `/v1/auth/pair/:id` | — → 204 (cancels active session, idempotent; if standalone login/completion already committed, returns 204 without undoing the login — read `GET` or `GET /v1/auth` after 204 when racing completion) |

Joiner states: `waiting` (display) / `connected` (scan) → `connected` →
`awaiting_code` → `offered` → `granted` → `completed` | `failed`.

### Holder routes (`/v1/devices/pair`)

Account-scoped (requires an open account; `401 auth.required` or
`503 auth.login_pending` otherwise; logout terminates active sessions and
closes SSE streams with `deauthorized`).

| Method | Path | Body / response |
|--------|------|-----------------|
| POST | `/v1/devices/pair` | `{mode: "display"\|"scan", payload?}` → 201 `{pairingId, mode, payload?, expiresAt}` |
| GET | `/v1/devices/pair/:id` | → `DevicePairSnapshot` (`payload` and `code` included while active, cleared once terminal) |
| GET | `/v1/devices/pair/:id/subscribe` | SSE: `ready`, `snapshot` (`DevicePairSnapshot`, `payload` and `code` omitted), `closed` (`session_ended` \| `deauthorized` \| `server_shutdown`) |
| POST | `/v1/devices/pair/:id/confirm` | — → `{code}` (approves peer and mints the 6-digit code once) |
| DELETE | `/v1/devices/pair/:id` | — → 204 (cancels active session, idempotent; returns 204 without changing a terminal session — read `GET` after 204 when racing completion) |

Holder states: `waiting` → `awaiting_approval` → `awaiting_code` →
`awaiting_accept` → `granted` → `completed` | `failed`.

### Snapshots, deadlines, `keySent` and redaction

- **Fields:** `AuthPairSnapshot` carries `pairingId`, `mode`, `state`,
  `expiresAt` (UTC RFC 3339), optional `payload`, `offer` (`accountId`,
  `accountName`, `networkId`), `accountId`, `peerId`, and `error`.
  `DevicePairSnapshot` carries `pairingId`, `mode`, `state`, `expiresAt`
  (UTC RFC 3339), `keySent`, optional `payload`, `code`, `peer` (`name`,
  `os`, `version`), `peerId`, and `error`.
- **Deadlines & scan admission:** each interactive step gets 120 s (capped at
  10 min total session lifetime), so `expiresAt` moves forward on state
  transitions; once granted, the 2 min boot-confirmation deadline runs from
  the grant (a managed `/claim` never extends it). In scan mode,
  `POST …/pair` dials the displayer over the relay before answering `201`, so
  the call can take several seconds and can fail directly with no session
  created (`503 pair.relay_unreachable`, `503 pair.peer_disconnected`,
  `409 pair.busy` when this server already has an active session in that role
  or the displayer is already claimed, `409 pair.rejected`, or
  `409 pair.expired`). After `201`, the session can still move to `failed` during admission (`pair.busy`,
  `pair.rejected`, `pair.expired`, or `pair.peer_disconnected` if not
  admitted within 5 s); a displayer that is already claimed or has just ended
  can surface either on `POST …/pair` or on the session after `201`, so
  clients must handle both. Mobile and desktop UIs should keep the pairing
  screen in the foreground and tell users not to close or background the app
  while pairing is active.
- **Slot release & `pair.grant_unconfirmed`:** the joiner frees its active
  slot as soon as `completed` is recorded (`POST /v1/auth` waits briefly for
  wire `done` delivery, so on high-RTT or unreachable relays the holder's
  slot remains `granted` — answering `409 pair.busy` — until `done` arrives,
  the holder cancels, or the post-grant timer expires). If the tunnel drops
  or times out after `keySent: true` before confirmation, the joiner may
  still be `completed` while the holder ends in `failed`
  (`pair.grant_unconfirmed`, `keySent: true`) and must warn the user. Clean
  local cancel, logout, or shutdown delivers a wire cancel (`pair.rejected`)
  to the remote peer while the local SSE stream closes with `closed{reason}`.
- **Redaction:** `GET` includes `payload` (display mode) and `code` (holder
  in `awaiting_code`) while active and clears them once terminal (`code` also
  clears on `awaiting_accept`). SSE `snapshot` frames always omit `payload`
  and `code`. The account seed is never serialized in any snapshot.

## CLI

```bash
# Joiner (default: display QR + ANYPAIR1 token on stderr)
any auth pair [--scan] [--device-name NAME] [--replace] [--yes] [--no-qr] [--invert-qr]

# Holder (default: read ANYPAIR1 token from stdin)
any devices pair [--display | --scan] [--yes] [--no-qr] [--invert-qr]
```

- Tokens are never accepted as positional arguments; scan mode reads from
  stdin. If the CLI is killed outright (`SIGKILL`) and cannot cancel the
  session, the displayed token or verification code remains live on the local
  server until its 120 s step deadline expires. See `01-cli.md` for flags,
  signal handling, prompt limits, exit codes, and stdout/stderr behavior.
