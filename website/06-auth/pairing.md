---
title: Device pairing
description: Pair a new device into an existing account with a QR code or ANYPAIR1 token and a 6-digit CPace verification code, without re-typing the recovery phrase.
order: 25
---
# Device pairing

Device pairing adds a new device to an existing account without copying `wallet.key` or re-typing the 12-word recovery phrase. An already-authorized **holder** transfers the account's 32-byte Ed25519 seed to a **joiner** over an ephemeral, relay-only `go-iroh` QUIC tunnel authenticated with a 6-digit CPace PAKE verification code (`ristretto255`). The BIP-39 mnemonic is never transmitted, so a device paired with a seed can pair further devices.

> **Why it matters.** Copying a phrase onto a headless server or phone exposes the root recovery secret to clipboards, shell history and terminal logs. Pairing moves only the 32-byte account seed over an end-to-end encrypted PAKE channel, mints a fresh device key on the joiner, and works even when sync nodes are unreachable as long as both sides share a relay.

## CLI flow

On the unauthorized joining server (`any run` started with no account), start pairing. By default `any auth pair` displays a compact UTF-8 QR code and `ANYPAIR1…` token on stderr:

```bash
# Joining device (displays QR + ANYPAIR1 token on stderr)
any auth pair --device-name "SSH Box" [--invert-qr]

# Existing authorized device (reads ANYPAIR1 token from stdin)
any devices pair
```

To reverse the direction — display on the existing device and scan on the joining device:

```bash
# Existing authorized device
any devices pair --display [--invert-qr]

# Joining device
any auth pair --scan --device-name "SSH Box"
```

Tokens are read from stdin and never accepted as positional arguments (treat the `ANYPAIR1` token as a short-lived secret). Prompts, QR art (`--invert-qr` or light-background `COLORFGBG` auto-detection for light terminals), sanitized peer/offer details (marked `[self-reported]` on holder approval) and warnings go to stderr; `SIGINT`, `SIGTERM`, and `SIGHUP` cancel the active server session before exiting. On completion, stdout prints the sanitized final snapshot JSON without `payload` or `code`; on a managed server, `any auth pair` prints the claimed `accountKey` JSON to stdout even if the subsequent `POST /v1/auth` fails or is interrupted so the caller can still persist the seed. Keep the pairing screen open in the foreground (do not close or background mobile apps) while pairing is active.

## HTTP and SSE flow

Pairing uses `p2p.global.relayUrls`. Check `GET /v1/auth` → `capabilities.pair` first (`409 pair.disabled` when disabled). Every `/v1/auth/pair/*`, `/v1/devices/pair/*` and `/v1/auth/derive` route is an [owner's operation](../operations/security-model.html#the-socket-loopback-and-tokens) and enforces a loopback `Host` header unconditionally.

```bash
# 1. Joiner starts a display session
curl -s -X POST http://127.0.0.1:2046/v1/auth/pair \
  -H 'Content-Type: application/json' \
  -d '{"mode": "display", "deviceName": "SSH Box"}'
# 201 {"pairingId": "…", "mode": "display", "payload": "ANYPAIR1…", "expiresAt": "…"}

# 2. Holder scans the token
curl -s -X POST http://127.0.0.1:2047/v1/devices/pair \
  -H 'Content-Type: application/json' \
  -d '{"mode": "scan", "payload": "ANYPAIR1…"}'
# 201 {"pairingId": "…", "mode": "scan", "expiresAt": "…"}
```

Both sides subscribe immediately to their SSE stream (`GET /v1/auth/pair/:id/subscribe` and `GET /v1/devices/pair/:id/subscribe`), which emits `ready`, `snapshot` frames (`payload` and `code` omitted on SSE; `GET` includes them while active and clears them once terminal; `expiresAt` is UTC and advances per step), and `closed` (`session_ended`, `server_shutdown`, plus `deauthorized` on holder streams):

1. Holder sees `state: "awaiting_approval"` with self-reported `peer` metadata (`name`, `os`, `version`), gates approval behind OS device unlock, and confirms via `POST /v1/devices/pair/:id/confirm`, receiving `{"code": "019283"}` once and entering `state: "awaiting_code"`.
2. Joiner sees `state: "awaiting_code"` and submits the 6-digit code via `POST /v1/auth/pair/:id/code` (`{"code": "019283"}`).
3. Joiner verifies the holder's signed account offer and `networkId`, enters `state: "offered"`, and confirms via `POST /v1/auth/pair/:id/confirm`.
4. Holder marks `keySent: true` before sealing and transmitting the 32-byte seed (irreversible once sent):
   - **Standalone joiner** persists a seed-only `wallet.key`, boots in place (entering `login_pending` until the tech space syncs), seeds the device registry name from `deviceName`, and confirms boot so both sides reach `state: "completed"`.
   - **Managed joiner** enters `state: "granted"`. The host claims the seed once via `POST /v1/auth/pair/:id/claim` (`{"accountId": "…", "accountKey": "<base64 32B seed>"}`), stores `accountKey`, and boots the account via `POST /v1/auth` with `{"accountKey": "…"}` (and `"replace": true` when switching). That boot completes both sides' pairing sessions.

Treat `peerId` in a completed snapshot as peer-reported until the account's device registry syncs. If the holder reaches any non-completed end after `keySent: true` (`pair.grant_unconfirmed`, cancel, disconnect, or shutdown), warn the user that the account seed was already transmitted and the other device may still boot the account.

## Seed-backed login and `/v1/auth/derive`

`POST /v1/auth` accepts `{"accountKey": "<base64 32-byte Ed25519 seed>"}` alongside `mnemonic` and `accountId` (all three mutually exclusive). On a standalone server (including one already running the account), logging in later with the matching `mnemonic` upgrades a seed-only `wallet.key` in place while keeping the existing device key.

Managed hosts migrating from storing a phrase to storing a 32-byte seed derive `{accountId, accountKey}` without touching disk or booting an engine:

```bash
curl -s -X POST http://127.0.0.1:2046/v1/auth/derive \
  -H "X-Any-Control-Token: $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"mnemonic": "w1 … w12"}'
# {"accountId": "A8g1…", "accountKey": "<base64 32-byte seed>"}
```

See [Accounts](accounts.html), [HTTP API](../reference/http-api.html#auth), and [Errors](../reference/errors.html).
