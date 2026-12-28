---
title: Profile
description: Read your own account id and metadata, publish the encrypted name, description and icon other members see, redeem an alpha access code and read the account's network limits.
order: 40
---
# Profile

Your profile is the name, description and icon attached to your account id. You write it once; it becomes visible in every space you belong to, without a per-space write, to every contact who holds your profile key.

## Reading your account

```bash
curl -s http://127.0.0.1:2046/v1/account
```

```json
{ "id": "A8g1…",
  "techSpaceId": "bafyrei…",
  "metadata": { "name": "Alice", "description": "writer, reader", "iconCid": "bafy…" },
  "deletion": { "state": "active", "fetchedAt": "2026-08-20T17:06:40Z" } }
```

| Field | Meaning |
|-------|---------|
| `id` | the account identity — what other people put into ACL grants, mentions and one-to-one derivations |
| `techSpaceId` | the account's private tech space — the `:spaceId` for account-level [bundles](../collaboration/bundles.html); it never appears in `GET /v1/spaces`; a key without full access does not get it, nor `deletion` |
| `metadata` | the profile as stored locally; omitted when never set on this device |
| `deletion` | the account's [deletion state](accounts.html#deleting-the-account-from-the-network) on the network; omitted while the network has never answered on this device |

`id` is the value you exchange out of band — via a link, a QR code, or a shared space's member list — so that someone can [add you by identity](../collaboration/acl.html) or [open a direct chat](../collaboration/one-to-one.html) with you.

## Updating the profile

```bash
curl -s -X PUT http://127.0.0.1:2046/v1/account/metadata \
  -H 'Content-Type: application/json' -d '{"name": "Alice", "description": "writer, reader, occasional debugger"}'
# → 204
```

```bash
any account set-metadata --name "Alice" [--description "..."]
```

At least one of `name` / `description` must be set; an all-empty body returns `400 request.missing_field`, and the body replaces both fields. The SDK persists the bytes to the local tech space and pushes them to the identity repository, so the new profile reaches every space you are a member of (identity-repository profile writes are ungated and publish immediately even without a sync plan; if refused for lack of a grant, the change still saves locally right away and republishes once a sync grant arrives). Read it back from a space's roster with `GET /v1/spaces/:id/members/me`.

`iconCid` is read-only on this route (`400 request.invalid_field`): the avatar is an image you upload, below. A name update keeps the avatar you have.

## Setting the avatar

The image is the raw request body, like a [file upload](../files/uploading.html). Its type is read from the bytes, not from the header: it must be a PNG, JPEG, GIF, WebP, AVIF, HEIC, HEIF, BMP, ICO, TIFF or JXL image, animated variants included — not SVG, which can carry script (`415 account.icon_not_image`) — and at most 1 MiB (`413 account.icon_too_large`):

```bash
curl -s -X PUT "http://127.0.0.1:2046/v1/account/icon?name=me.png" \
  -H "Content-Type: image/png" --data-binary @me.png
# → {"name": "Alice", "iconCid": "bafy…"}

any account set-icon me.png
any account icon -o me-back.png      # GET /v1/account/icon
any account delete-icon              # DELETE /v1/account/icon
```

The reply's `iconCid` is the image's content address — what every directory row and members row shows for you once your profile resolves there, and what a client keys its avatar cache on: a new image is a new cid. `GET /v1/account/icon` streams the bytes back (`Range` supported; `404 account.icon_not_found` when none is set; `409 file.not_available` on another device of yours that has synced the profile but not yet the avatar's file row or its bytes).

The image is stored as a file in your account's tech space, encrypted with its own key, and published to contacts only once its network backup is confirmed — a contact never holds a reference it cannot fetch. Until then (including while the account lacks a sync plan and the backup waits in `plan_required`) contacts see no avatar, so replacing one shows as a short gap rather than the old picture. The key is sealed inside your profile, so exactly the people who can read your name can see your picture; the sync nodes and the object store hold ciphertext.

## Who can see it

The bytes pushed to the network are encrypted with an account-derived key that is shared with a contact only through an already-encrypted channel: a shared space's ACL metadata, or a one-to-one invite. A peer who has not received the key sees your **account id only**, with empty `name` / `description` / `iconCid`, until the key arrives and their background fetch resolves the profile.

> **Why it matters.** Publishing a display name on a hosted service means the service knows it. Here the relay stores ciphertext; the set of people who can read your name is exactly the set of people you have shared data with.

On the receiving side this shows up in two places, both of which must tolerate an empty name:

| Surface | What it shows |
|---------|---------------|
| `GET /v1/spaces/:id/members` | roster with roles; `name` / `iconCid` resolved from the same cache, with the join-time metadata as the baseline |
| `GET /v1/identities` | the account-global [directory](identities.html); rows surface id-only until resolved |

The picture behind a row's `iconCid` comes from `GET /v1/identities/:identity/icon` ([identities](identities.html#avatars)).

> **Note.** Profile writes are account-wide, not per space. There is no per-space display name; the join-time `metadata` passed to `POST /v1/spaces/join` seeds what members see before your profile key resolves, and is superseded once it does.

## Redeeming an access code

An alpha invite code raises the account's limits. The server signs `{purpose, ownerAnyId, code, ts}` with the account key and posts it to the invite service configured as `access.redeemUrl`, so the key never leaves the server and the client never talks to that service:

```bash
curl -s -X POST http://127.0.0.1:2046/v1/account/access-code -H 'Content-Type: application/json' -d '{"code": "K7QX-4MDP-…"}'
# → {"status": "accepted", "redemptionId": "…"}

any account redeem K7QX-4MDP-…
```

`status` is `accepted` (the limits grant is on its way, and the SDK begins polling for the new sync-grant receipt) or `already_redeemed` (this account redeemed a code before; nothing is consumed). The code is compared upper-cased with whitespace removed. The route is also served while a login waits for its first sync (`GET /v1/auth` reporting `login.sync: "plan_required"`), so an account can activate a sync plan before its initial sync completes.

| Status | Code | When |
|--------|------|------|
| 409 | `access.disabled` | no `access.redeemUrl` configured |
| 404 | `access.code_not_found` | unknown code |
| 409 | `access.code_unusable` | disabled, expired or exhausted code (`details.code`) |
| 400 | `access.request_rejected` | the service refused the request (`details.code`) |
| 401 | `access.signature_rejected` | the service could not verify the account's signature |
| 429 | `access.rate_limited` | the service is throttling this client |
| 500 | `internal` | account key unavailable or request encoding failed |
| 502 | `access.unavailable` | the service is unreachable or answered unexpectedly |
| 503 | `server.unavailable` | a waiting login was cancelled before the invite service was called |

## Reading the account's limits

The any-sync network grants each account a file-storage pool, a number of shared spaces it may own and a number of child spaces its spaces may have. `GET /v1/account/limits` reads them:

```bash
curl -s http://127.0.0.1:2046/v1/account/limits
any account limits
```

```json
{
  "storage": {
    "limitBytes": 1073741824,
    "usageBytes": 52428800,
    "fetchedAt": "2026-08-20T17:06:40Z"
  },
  "sharedSpaces": {
    "limit": 3,
    "fetchedAt": "2026-08-20T17:06:40Z"
  },
  "childSpaces": {
    "limit": 10,
    "fetchedAt": "2026-08-20T17:06:40Z"
  }
}
```

`storage` is one pool for the whole account: on shared, personal, and other non-1-1 spaces the file nodes charge every durable file to the **space owner** regardless of which member uploaded it (uploading as a participant in someone else's space does not consume your pool, and transferring ownership moves the space's counted usage to the new owner), while on 1-1 spaces each member's uploads draw from their own pool. `usageBytes` is the bytes of durable files charged to this account's pool.

`sharedSpaces.limit` is how many shared spaces the account may own. The coordinator refuses to make another space shareable beyond it, and the share answers `409 acl.limit_reached`.

`childSpaces.limit` is a limit of its own: how many [child spaces](../collaboration/child-spaces.html) the spaces the account owns may have together, whoever created them. A child past it is refused with `refusal: "child_limit_reached"` on its row.

The network's limit of spaces for one account is not in this answer: a child its creator pushes while at that limit holds `refusal: "space_limit_reached"`.

The network accounts the pool on its own schedule, so a redeemed code or a finished backup shows some minutes later. A file the pool has no room for stays `limited` ([status and durability](../files/status-and-durability.html)) until the pool grows or files are deleted.

The file nodes answer `storage`, and the coordinator answers `sharedSpaces` and `childSpaces` together. The server keeps each answer in the device's database, and `fetchedAt` says when the network gave it. Requests a few seconds apart share one answer.

A request waits for the network at most five seconds, and not at all while the network is failing or slower than that, so give it a longer timeout than five seconds. A part the network has not answered is its last answer.

A part is missing when the network never answered for it on this device: a device that has never been online, or one that runs with no network, reads `{}`. `storage` is also missing on a network that has no file nodes or keeps no account pool, and `childSpaces` while the coordinator gives no such limit. The route answers `200` in every one of these cases.

> **Why it matters.** On a hosted backend a quota is a gate in front of the database. Here the limits bound only what the network stores and shares for the account: every read, write and query runs on the device without them, so this route answers with no network at all.

## Related

- [Accounts](accounts.html) — where the account id comes from.
- [Identities](identities.html) — resolving other people's profiles.
- [Members and roles](../collaboration/members-and-roles.html) — the per-space roster that carries profiles alongside rights.
