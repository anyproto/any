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
(`joiner` or `holder`), an ephemeral iroh endpoint id, and the displayer's
relay URL in uppercase Base32 (QR Alphanumeric compatible). A scanner accepts
only tokens from the opposite role (`pair.wrong_role`) whose relay URL matches
one of the scanner's configured `p2p.global.relayUrls` (`pair.bad_payload`).

## Protocol flow

1. **Relay-only tunnel.** Both sides open ephemeral, relay-only iroh endpoints
   (no local IP addresses advertised, no hole punching) and connect over the
   shared relay under ALPN `any-sync/pair/1`.
2. **Device approval (holder).** The joiner sends its self-reported device
   metadata (`name`, `os`, `version`). The holder moves to `awaiting_approval`
   and displays the metadata clearly marked as self-reported. When the user
   approves (`POST /v1/devices/pair/:id/confirm`), the holder generates a
   6-digit verification code and enters `awaiting_code` / `awaiting_accept`.
3. **PAKE authentication (joiner).** The joiner reaches `awaiting_code` and
   submits the 6-digit code (`POST /v1/auth/pair/:id/code`). Both sides run
   CPace over `ristretto255` bound to the session transcript. A wrong code
   aborts the session (`pair.wrong_code`) and counts toward the holder's
   wrong-code cooldown (3 failures in 10 minutes → 60 s `429 pair.cooldown`
   with `Retry-After`).
4. **Signed account offer (joiner).** After PAKE succeeds, the holder sends a
   signed offer carrying `accountId`, `accountName`, and `networkId`. The
   joiner verifies the Ed25519 signature against `accountId`, checks
   `networkId` against the server's configured network and any existing
   `network.json` pin (`pair.network_mismatch`), and enters `offered`.
5. **Offer confirmation and key grant.** Once the joiner confirms the offer
   (`POST /v1/auth/pair/:id/confirm`), the holder transmits the 32-byte
   account seed (`keySent: true`) and waits for boot confirmation:
   - **Standalone joiner:** the server automatically persists a seed-only
     `wallet.key` (with a fresh device key, never a mnemonic), boots the
     engine in place (entering `login_pending` until the tech space syncs over
     sync nodes or P2P), seeds the device display name from `deviceName`, and
     sends the new `peerId` back to the holder so both sides reach `completed`.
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
  optional `index`) whose derived account matches an existing seed-only
  `wallet.key` atomically upgrades `wallet.key` to store the mnemonic while
  preserving the existing `deviceKey` (same `peerId`).
- **`POST /v1/auth/derive {"mnemonic": "…", "index"?: N}`** derives
  `{accountId, accountKey}` from a BIP-39 phrase without touching disk or
  booting an engine, so a managed host can migrate from storing a phrase to
  storing a 32-byte seed.

## Relay enablement and configuration

Pairing uses `p2p.global.relayUrls` (`config.P2P.PairingEnabled()`):

- On the embedded production network, packaged relays enable pairing by
  default unless `p2p.enabled: false` suppresses them.
- On a custom or staging network, configuring explicit `p2p.global.relayUrls`
  enables pairing even when `p2p.global.enabled: false` turns off permanent
  global P2P endpoints.
- Mobile hosts pass comma-separated HTTPS relay URLs and the `GlobalP2P`
  tristate through `embedded.Options.RelayUrls`, Android
  `Mobile.startWithOptions(StartOptions)`, or iOS
  `AnyLibStartWithOptions(AnyLibStartOptions)`.
- `GET /v1/auth` reports whether pairing is available in `capabilities.pair`.
  When disabled, start routes answer `409 pair.disabled`.

## HTTP and SSE surface

Every `/v1/auth/pair/*`, `/v1/devices/pair/*`, and `/v1/auth/derive` route is
an **owner's operation** (`32-local-auth.md`): it requires the owner's
credential (`X-Any-Control-Token` on managed servers; server token or none
while optional on standalone servers; refused to app tokens and limited keys
with `403 token.forbidden`) and enforces a loopback `Host` header
unconditionally (`403 request.foreign_host`).

### Joiner routes (`/v1/auth/pair`)

Available while unauthorized on standalone servers (refused with
`409 auth.already_authorized` once authorized) and in any auth state on
managed servers.

| Method | Path | Body / response |
|--------|------|-----------------|
| POST | `/v1/auth/pair` | `{mode: "display"\|"scan", payload?, deviceName?}` → 201 `{pairingId, mode, payload?, expiresAt}` |
| GET | `/v1/auth/pair/:id` | → `AuthPairSnapshot` (`payload` included while active, cleared once terminal) |
| GET | `/v1/auth/pair/:id/subscribe` | SSE: `ready`, `snapshot` (`AuthPairSnapshot`, `payload` omitted), `closed` (`session_ended` \| `deauthorized` \| `shutdown` \| `overflow`) |
| POST | `/v1/auth/pair/:id/code` | `{code: "000000"}` → 204 |
| POST | `/v1/auth/pair/:id/confirm` | — → 204 (accepts the signed offer) |
| POST | `/v1/auth/pair/:id/claim` | — → `{accountId, accountKey}` (managed only, once in `granted`; `409 pair.already_claimed` on repeat) |
| DELETE | `/v1/auth/pair/:id` | — → 204 (cancels active session, idempotent) |

Joiner states: `waiting` (display) / `connected` (scan) → `connected` →
`awaiting_code` → `offered` → `granted` → `completed` | `failed`.

### Holder routes (`/v1/devices/pair`)

Account-scoped (requires an open account; `401 auth.required` or
`503 auth.login_pending` otherwise).

| Method | Path | Body / response |
|--------|------|-----------------|
| POST | `/v1/devices/pair` | `{mode: "display"\|"scan", payload?}` → 201 `{pairingId, mode, payload?, expiresAt}` |
| GET | `/v1/devices/pair/:id` | → `DevicePairSnapshot` (`payload` and `code` included while active, cleared once terminal) |
| GET | `/v1/devices/pair/:id/subscribe` | SSE: `ready`, `snapshot` (`DevicePairSnapshot`, `payload` and `code` omitted), `closed` |
| POST | `/v1/devices/pair/:id/confirm` | — → `{code}` (approves peer and mints the 6-digit code once) |
| DELETE | `/v1/devices/pair/:id` | — → 204 (cancels active session, idempotent) |

Holder states: `waiting` → `awaiting_approval` → `awaiting_code` →
`awaiting_accept` → `granted` → `completed` | `failed`.

### `keySent` and `pair.grant_unconfirmed`

`DevicePairSnapshot.keySent` turns `true` as soon as the holder writes the
account seed onto the tunnel. If the tunnel drops or times out before the
joiner confirms boot, the holder transitions to `failed` with
`pair.grant_unconfirmed` and `keySent: true`. Clients must warn the user that
the account key was already sent and the joining device may still boot the
account.

### Secrets redaction

`GET /v1/auth/pair/:id` and `GET /v1/devices/pair/:id` include `payload` (in
display mode) and `code` (holder in `awaiting_code`) while the session is
active so a reloading UI can re-render them, and clear both once the session
reaches a terminal state (`code` is also cleared on entering `awaiting_accept`).
SSE `snapshot` frames omit `payload` and `code` on every frame. The account
seed is never serialized in any snapshot.

## CLI

```bash
# Joiner (default: display QR + ANYPAIR1 token on stderr)
any auth pair [--scan] [--device-name NAME] [--replace] [--yes] [--no-qr]

# Holder (default: read ANYPAIR1 token from stdin)
any devices pair [--display | --scan] [--yes] [--no-qr]
```

- Tokens are never accepted as positional arguments (avoiding process-list and
  shell-history leaks); scan mode reads the token from stdin.
- Terminal QR codes (`internal/qr`) use compact UTF-8 half-block glyphs with a
  2-module light quiet zone so a 136-character `ANYPAIR1` token fits inside an
  80×24 terminal.
- All interactive prompts, QR art, `%q`-escaped peer/offer metadata (with
  `[self-reported]` on holder approval), and `keySent` warnings go to stderr.
- On completion, stdout prints the sanitized final snapshot JSON without
  `payload` or `code`.
