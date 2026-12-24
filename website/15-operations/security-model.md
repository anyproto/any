---
title: Security model
description: Loopback and tokens guard the server, end-to-end encryption guards the data — what each protects, what the CORS allowlist is for, and what the server does not provide.
order: 50
---
# Security model

There are two boundaries. The HTTP socket is **localhost-only**, and its callers send a **token**. The token is optional by default, and then anyone who can run a process on the machine can call the server; with `auth.requireTokens` on, a call without one is refused. The data is **end-to-end encrypted before it syncs**: sync nodes, coordinator, file nodes and the push node relay ciphertext they cannot read. Neither boundary covers the disk or outside providers — the data dir is not encrypted at rest, and an online embedder reads the text it embeds. Understanding which boundary protects what is most of operating `any` safely.

## The socket: loopback and tokens

- The server binds `127.0.0.1` (or another loopback address) and refuses anything else with a clear error. There is no TLS and no rate limiting on the API.
- **App tokens.** The server's owner creates one with `POST /v1/tokens`, and the app sends it as `Authorization: Bearer <token>`. It opens the whole API but the owner's operations. The server keeps only its hash, in memory, so every token ends when the server stops; one tied to the account also ends on logout and on an account switch.
- **Keys** are for tools that are not ours. A key lasts until you revoke it and opens the spaces you chose, each to read or to read and write ([below](#keys-for-outside-tools)).
- **The owner's operations** — signing in and out, switching or deleting the account, creating tokens, managing keys, the local-discovery switch, `POST /v1/shutdown` — need the owner's credential, and no app token or key opens them. A managed server takes the control token its host holds, whether or not tokens are required. A standalone server takes its own token, which it leaves in a file for its user and the CLI sends for you, or none while tokens are optional; it refuses `POST /v1/shutdown`, `DELETE /v1/auth` and account switches to everyone (`403`).
- **Tokens are optional by default**: a call without one is served, but for the owner's operations of a managed server. A token that is sent is always checked. [Requiring them](#requiring-tokens) refuses every call without one.
- Lifetime stays uid-bounded: any same-user process can `any stop` or `kill` a server, token or not.

> **Why it matters.** Because the server never listens off-host, the whole remote attack surface is the any-sync protocol, which carries ciphertext and signed ACL records.

### Requiring tokens

Set `ANY_AUTH_REQUIRE_TOKENS=true`, or in the config file:

```yaml
auth:
  requireTokens: true
```

It is off by default, and fixed until the server restarts. With it on:

- every call without a token answers `401 token.invalid`, `/debug/pprof/*` included. Only three calls answer without one: `GET /v1/health`, with `status`, `version` and `tokensRequired: true` and nothing about the account or the network, and the two with which a tool [asks for a key](#a-tool-asks-for-its-key) and collects it. The owner's operations of a managed server take the control token instead (`403 control.forbidden` without it);
- the `/ui` debug page is not served;
- an `<img>` or a `<video>` needs a [signed link](#file-links);
- a request whose `Host` is not `localhost` or a loopback IP answers `403 request.foreign_host`, which stops a web page whose own domain points at `127.0.0.1`.

The CLI goes on working on a standalone server. For another program, create a token:

```bash
TOKEN=$(any token create my-script | jq -r .token)     # printed once
curl -H "Authorization: Bearer $TOKEN" http://127.0.0.1:2046/v1/spaces
```

`401 token.invalid` on a call with a token, or with none, means the caller needs a new token and says nothing about the account. If you hold the owner's credential, drop the old token before you create a new one (unset `ANY_TOKEN` before `any token create`): a request that carries it is refused. A program that was given its token leaves that to its host, which decides whether it gets another one. `401 auth.required` means no account is open. Until one is, the server cannot tell an unknown token from a [key](#keys-for-outside-tools), so an old token gets that answer too, the sign-in call included: drop it before you sign in.

> **Note.** A token does not protect from a program that runs as your user and reads your files: it can read the standalone server's token and the data dir itself.

### File links

An `<img>` or a `<video>` cannot send a token. An app that owns a managed server signs the URL instead, with the control token it holds:

```js
import { createHmac } from "node:crypto";

const path = `/v1/spaces/${spaceId}/files/${fileId}/content`;
const linkKey = createHmac("sha256", controlToken).update("any file links v1").digest();
const sig = createHmac("sha256", linkKey).update(`${accountId}\n${path}`).digest("hex");
const url = `http://${address}${path}?sig=${sig}`;
```

`address` is the one the server printed after `LISTENING` or returned from the start, and `accountId` the id of the open account. The avatars, `/v1/account/icon` and `/v1/identities/:identity/icon`, are signed the same way; no other route takes `sig`. Only the path is signed, so a thumbnail (`&variant=thumb`) has the signature of its original.

A link stays the same as long as the control token and the account do, also over a restart on the same port. When a mobile app's server comes back on another port, put the new `address` into the URL; the signature stays. A wrong signature, or one for another account, answers `401 token.invalid`: check which account is open and sign again. A new app token doesn't help. A page may get links or the link key, which opens files and avatars for reading and nothing else, but never the control token. A standalone server has no control token and takes no links.

### Keys for outside tools

Give a tool a key instead of a token when it should not see everything:

```bash
any key create "Any Agents" --app any-agents --space "$SPACE=write"
```

```json
{
  "key": "9c1e…",
  "id": "1f0a…",
  "name": "Any Agents",
  "app": "any-agents",
  "spaces": [{ "spaceId": "bafy…", "access": "write" }],
  "createdAt": "2026-01-01T10:00:00Z"
}
```

`key` is printed once; the server keeps its hash, in the account's database. The tool sends it like any token, in `Authorization: Bearer`.

- `--space <id>=read` or `=write`, repeatable, names single spaces. `--all-spaces read|write` opens every space, the ones to come too. `--full-access` opens what an app token opens. With none of them the tool starts with no space and creates its own.
- In its spaces a tool works with objects, types, files, chats, search and history, and reads the member list. `GET /v1/spaces` shows it those spaces only, without their push keys and your private settings.
- Another space, a write where the key only reads, member changes, invites, deleting a space, and every route that spans spaces answer `403 token.forbidden`.
- A space the tool creates joins its key, to read and write.
- A tool marks its spaces with [bundles](../collaboration/bundles.html) under `app:<its slug>/`. It can't install, change or remove those of another app.
- `--app` is the tool's slug. It never changes, and it is the only app the key can register on this device.

`any key list` shows the keys and when each was last used. `any key change <id> <name>` with the same flags replaces the name and all the access. `any key revoke <id>` ends the key: its next call answers `401 token.invalid`, and its open streams end with `closed{reason: "deauthorized"}`.

A key belongs to one account and works while that account is open. While none is, during a restart or before a sign-in, it answers `401 auth.required`: the tool keeps its key and tries again later. `401 token.invalid` is final, the key was revoked or belongs to another account, and the tool asks you for a new one. `GET /v1/keys/me` tells a tool what its key opens.

### A tool asks for its key

You don't have to create the key and paste it into the tool. The tool asks and shows a short code, and you allow it:

```bash
any key approve K7P4QX
```

The command shows who asks and what for, lets you pick the spaces, and asks to confirm. Spaces that a tool with the same slug has used before come first, and Enter takes those marked for the use that nobody else is in. Check that the code is the one your tool shows: the name is the tool's own, and nobody has verified it. The tool gets what you pick, not what it wants. `any key deny K7P4QX` refuses it, and `any key requests` lists the tools that wait. In a script, name the spaces and skip the questions:

```bash
any key approve K7P4QX --yes --space "$SPACE=write:app:any-agents/team"
```

**If you write such a tool**, it takes two calls, both without a token. First ask, with a slug of your own and the uses you have for a space, each as `app:<slug>/<use>`:

```bash
curl -s -X POST http://127.0.0.1:2046/v1/key-requests -H 'Content-Type: application/json' -d '{
  "app": "any-agents", "name": "Any Agents",
  "spaces": [{ "bundle": "app:any-agents/team", "title": "Shared with your team", "access": "write" }]
}'
```

```json
{ "id": "7d1c…", "secret": "e02b…", "code": "K7P4QX", "expiresAt": "2026-01-01T10:05:00Z" }
```

Show the code to the user, and collect every second or two until `expiresAt`, five minutes later:

```bash
curl -s -X POST http://127.0.0.1:2046/v1/key-requests/7d1c…/collect -H 'Content-Type: application/json' -d '{ "secret": "e02b…" }'
```

```json
{
  "status": "allowed",
  "key": "9c1e…",
  "id": "1f0a…",
  "name": "Any Agents",
  "app": "any-agents",
  "spaces": [{ "spaceId": "bafy…", "access": "write" }],
  "createdAt": "2026-01-01T10:01:30Z",
  "wanted": [{
    "bundle": "app:any-agents/team",
    "state": "approved",
    "spaces": [{ "spaceId": "bafy…", "access": "write", "installed": false, "shared": true }]
  }]
}
```

- While the user has not answered, the reply is `{"status": "waiting"}`. `403 key_request.denied` means no: don't ask again by yourself. `404 key_request.not_found` means that the request is over.
- The key comes once. Keep it where only the user can read it.
- `wanted` says what became of each use, and `GET /v1/keys/me` repeats it later. `approved`: use the listed spaces, and install your bundle where `access` is `write` and `installed` is false (`POST /v1/spaces/:spaceId/bundles`), which marks the space for the user's other devices. A space you only read you use as it is. Don't make that bundle `derived`: such a one can't be removed. On `409 bundle.not_ready` the space hasn't arrived on this device: try again before you use it. `403 space.read_only` means that you only read in this space: use it like that. `not_approved`: a space carries your bundle and the user didn't give it to you for this use, so say so and create one only when asked. `none`: no space carries your bundle, so create one if you need it, and install the bundle. If you have spaces from before that you never marked, install your bundles there before you ask. `syncing`: this device hasn't seen all spaces yet, so create nothing and ask again every few seconds.
- `shared` says that somebody else is in the space, and any member who can write there may have marked it. Ask your user before you put private data into it, and when several spaces serve a use that needs one.
- Trust `shared: false` only together with `installed: true`: both are also `false` for a space this device hasn't read yet. So install the bundle and read `GET /v1/keys/me` again before you put private data there.
- `none` is certain. With one device on the account it comes at once, also offline. With several, the network has to confirm the spaces after each start of the server, so offline the answer stays `syncing` until the user picks a space for you.
- To ask for more spaces later, send the same request with your key in `Authorization`. The key stays the same. If the user picks a space that the key already has, the new access replaces the old; the rest of what the key opens stays.
- `429 key_request.too_many` means that five requests already wait. A request with an `Origin` header answers `403 request.from_web_page`: a web page can't ask.

## CORS: a fixed allowlist, not a hole

Browsers enforce CORS on top of the socket. The server allows exactly the origins the bundled desktop-shell webview runs at:

| Origin | Why |
|---|---|
| `tauri://localhost` | the desktop app's webview on macOS / Linux |
| `http://tauri.localhost` | the same on Windows |
| `http://localhost:5173`, `http://127.0.0.1:5173` | the desktop app's dev server |

Custom schemes are unclaimable by web content and `.localhost` is pinned to loopback, so no remote web page can present these origins. Allowed headers are `Content-Type`, `Accept`, `Range` (ranged file downloads), `Authorization` (the app's token) and `X-Any-Control-Token` (the owner's operations; the control token itself belongs in the native host, not in a page). One response header is exposed to these origins, `Retry-After`, which `409 space.not_pushed` carries on the [sharing routes](../collaboration/invites.html). Requests without an `Origin` header — curl, the CLI, same-origin — are unaffected. CORS gates web pages only: what gates a local process is the token.

## The data: end-to-end encryption

- Every space's content is encrypted with keys derived from the space's ACL; members receive the read key through signed ACL records. Sync and file nodes store and relay ciphertext only.
- Identity is a keypair. The account key is derived from the mnemonic; each device holds its own device key. Membership, roles and invites are signed ACL records, so a node cannot grant itself access ([ACL](../collaboration/acl.html)).
- Profiles pushed to the identity directory are encrypted too — a contact's name resolves only once their key arrives through a shared space or a direct-space invite ([Identities](../auth/identities.html)).
- Push notifications are encrypted by the sender with keys derived from ACL state; the push node sees topics, not content ([Push](../notifications/push.html)).
- Files are encrypted as UnixFS DAGs before leaving the device ([Files](../files/index.html)).
- Search indexing is outside this boundary: with the default `index.embedder: auto` the text of indexed documents and search queries goes to the online embedding provider; `local` keeps it on the device ([Embedders](../search/embedders.html)).

What the network can observe: which peer ids sync which space ids, each space's ACL (member public keys and permissions), object and change ids, DAG shape, sizes and timing, and push topics. What it cannot: field values, records, file contents and names, space names, profiles or message text ([Encryption](../understanding/encryption.html)).

## Models and external services

Neither boundary covers an inference request. A model provider reads the prompt the harness sends it — selected history, recalled memories, tool results — and a connector's service reads its API calls; end-to-end encryption protects the data at rest and between members, not the copy you hand to a provider. Search embeddings are the other outbound path and are configured apart from agent inference: `index.embedder: auto` embeds through the online primary with a local fallback, `local` keeps it on the device ([Configuration](configuration.html#local-embeddings), [Conversations](../agents/conversations.html#the-message-model)).

## Secrets on this machine

| Secret | Where | Notes |
|---|---|---|
| mnemonic | standalone: inside `wallet.key`; managed: memory only — the host supplies it over `POST /v1/auth` on every boot | printed once by `any init`; back it up, it is the account |
| `wallet.key` | `<account-dir>/wallet.key`, mode 0600 | standalone; holds the mnemonic and this device's key as plain JSON unless a passkey encrypts it (`ANY_WALLET_PASSKEY` or `--passkey-stdin`, never an interactive prompt) — whoever reads a plain file holds the account |
| `device.key` | `<account-dir>/device.key`, mode 0600 | managed; the device key only — the host supplies the account key on each boot and the server holds it in memory |
| control token | printed once as `CONTROL_TOKEN <hex>` to the spawning host, or passed in-process | managed; never logged, never on disk; the CLI takes it from `ANY_CONTROL_TOKEN`; the key of [file links](#file-links) is made from it |
| server token | `<root>/server-<ip>-<port>.token`, mode 0600 | standalone; opens everything on the server at that address; new on every start, removed when a clean shutdown starts; one left by a killed server opens nothing |
| app tokens | the app that asked for them; the server holds hashes, in memory | shown once, by the call that creates them; the CLI takes one from `ANY_TOKEN` |
| keys | the tool that got one; the server holds hashes, in `sdk/` | shown once, by the call that creates them; last until revoked |
| embedder API key | `index.openai.apiKey` | sent as a Bearer header, never logged |
| data on disk | `sdk/`, `index/`, `files/` | not encrypted at rest: records, the local store and indexed text are readable without the wallet; `files/` holds file content encrypted. Protect the directory like a key store ([Data directory](data-dir.html)) |

Windows has no file mode 0600: there the rights of the data dir decide who can read these files, so keep it out of shared folders.

Error responses never carry file paths or internal types; stack traces go to the server log, not the body ([Errors](../reference/errors.html)).

## Local-network peers

LAN discovery (`p2p`) announces this device over mDNS. The space exchange proves membership per space and reveals only the set of spaces two peers share; a stranger on the LAN sees an empty list. Disable with `p2p.enabled: false`, or isolate a deployment with `p2p.serviceName` ([Networks](networks.html)).

## What the server does not provide

| Not provided | Consequence |
|---|---|
| remote access | no non-loopback bind, no TLS |
| several accounts per process | one server = one account; a second account is a second process |
| install / service files | you run `any run` under your own supervisor |
| API-level rate limiting | none; the socket is local |

Programs and agents that run inside the data — the sandboxed Python runtime — have their own boundary, the effect system, which is described under [Programs and effects](../understanding/programs-and-effects.html) and [Limits](../programs/limits.html).
