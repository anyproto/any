---
title: Invites
description: Mint, share, list and revoke invite tokens; the request-to-join flow; public read-only guest keys.
order: 20
---
# Invites

An invite is a shareable token. The owner mints it, passes the string out of band, and the joiner pastes it back to request membership. A guest key is the same mechanism for public read-only access — no request, no approval.

## Endpoints

| Method | Path | Purpose |
|--------|------|---------|
| POST | `/v1/spaces/:spaceId/invites` | mint an invite → `201`; replaces any prior invite; owner only |
| GET | `/v1/spaces/:spaceId/invites` | list active invite records |
| GET | `/v1/spaces/:spaceId/invites/:recordId` | one record; `404 invite.not_found` |
| DELETE | `/v1/spaces/:spaceId/invites` | revoke all invites |
| DELETE | `/v1/spaces/:spaceId/invites/:recordId` | revoke one invite |
| POST | `/v1/spaces/join` | join with a token (invite or guest, auto-detected) |
| POST | `/v1/spaces/:spaceId/guest-key` | mint the public read-only guest key → `201` (owner only, idempotent) |
| DELETE | `/v1/spaces/:spaceId/guest-key` | revoke the guest key and rotate the read key; `404 guest_key.not_found` when none is active |

## Mint and share

```sh
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/invites
# → 201
```

```json
{ "spaceId": "bafyrei…", "inviteToken": "5ZHbdx…" }
```

`inviteToken` is a base58-packed `(spaceId, invitePrivKey)`. Share the string however you like — a link, a QR code, a message. Only the owner can mint: the coordinator refuses to make the space shareable for anyone else, and the call answers `403 acl.forbidden`. It also refuses once the owner's plan is at its [shared-spaces limit](../auth/profile.html#reading-the-accounts-limits), and the call answers `409 acl.limit_reached`.

```sh
any invite create <spaceId>
```

## Join

```sh
curl -s -X POST http://127.0.0.1:2046/v1/spaces/join \
  -H 'Content-Type: application/json' -d '{"inviteToken": "5ZHbdx…", "metadata": {"name": "Bob", "iconCid": "…"}}'
# → 202 SpaceInfo   (status "joining")
```

```sh
any join --token <invite> [--name Bob] [--icon-cid CID]
```

The join is a **request**: the SDK submits it, writes a synced `joining` row into the joiner's space list, and returns `202`. Every device on the joiner's account holds the space as `joining` and answers `409 space.not_accepted` until resolved — watch `GET /v1/spaces/:id` or the [live space list](../realtime/space-list.html) for `status: "active"` (owner called [`POST …/acl/accept`](acl.html)) or `deleted` (declined).

`metadata` seeds the display name visible to members before the joiner's encrypted [profile](../auth/profile.html) resolves. Common rejections: `400 invite.invalid` (malformed), `410 invite.revoked` (revoked invite token; revoked guest keys are allowed through), `409 space.deleted` (previously deleted space; declined or withdrawn joins can re-request), and `409 space.already_member` (`details.spaceId`).

Until accepted, the joiner can withdraw from any device of the account with `POST /v1/spaces/:spaceId/acl/cancel-join` (or `DELETE /v1/spaces/:spaceId`, which on a `joining` row is a withdrawal, not a tombstone): the row then reads `deleted` everywhere and a later join with a valid token re-requests. If the owner accepted first, or the row is no longer `joining`, the call answers `409 space.join_not_pending` — re-read `GET /v1/spaces/:id` instead of retrying.

## List and revoke

```sh
curl -s http://127.0.0.1:2046/v1/spaces/$SPACE/invites
```

```json
{ "invites": [
    { "recordId": "bafyrei…", "permission": "none", "inviteToken": "5ZHbdx…" } ] }
```

Pass `recordId` to `DELETE …/invites/:recordId` to revoke one invite, or `DELETE …/invites` to revoke all in one batch.

```sh
any invite list       <spaceId>
any invite get        <spaceId> <recordId>
any invite revoke     <spaceId> <recordId>
any invite revoke-all <spaceId>
```

> **Note.** `inviteToken` on a read is the same string the mint returned, recovered from the minting account's synced custody — the ACL record itself carries only the invite public key. It is present only on the devices of the account that minted the invite; every other member gets the row without it. Treat the field as optional and offer "regenerate to get a shareable code".

## Guest key: public read-only access

```sh
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/guest-key
# → { "spaceId": "…", "inviteToken": "…" }
```

One guest identity per space, idempotent — repeated calls return the same token; owner only. Anyone holding the token joins through the regular `POST /v1/spaces/join`; the guest kind is encoded in the token and auto-detected. No join request, no approval, no per-user ACL entry: the join answers `201 SpaceInfo` (`202` while the space still loads in the background), the space loads read-only with `ownRole: "guest"`, and writes return `403 space.read_only`. An account that tracks the space outside guest mode gets `409 space.already_member`, or `202` with its `joining` row while its member request is pending.

```sh
any invite guest-key        <spaceId>
any invite guest-key-revoke <spaceId>
```

`DELETE …/guest-key` removes the guest identity from the ACL and **rotates the read key**: every guest copy stops receiving new content and flips to `status: "guest_revoked"` (the local copy stays readable). A later create mints a fresh key; old tokens die permanently.

Guests drop a space with the regular `DELETE /v1/spaces/:spaceId`. For guest spaces the delete marker is non-terminal — a later join with a valid guest token re-adds the space and re-pulls state from the network.

## Adding by identity instead

When you already know someone's account id you can skip the token round-trip: [`POST …/acl/add`](acl.html) puts them on the ACL directly, and the space surfaces on their side as an `invite_pending` row they accept or decline.

```sh
any invite pending                  # direct-add invites awaiting my approval
any invite accept  <spaceId>
any invite decline <spaceId>
```
