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
| POST | `/v1/spaces/:spaceId/invites` | mint an invite → `201`; one per space, `409 invite.duplicate` while one exists; owner and admins |
| GET | `/v1/spaces/:spaceId/invites` | list active invite records |
| GET | `/v1/spaces/:spaceId/invites/:recordId` | one record; `404 invite.not_found` |
| DELETE | `/v1/spaces/:spaceId/invites` | revoke all invites |
| DELETE | `/v1/spaces/:spaceId/invites/:recordId` | revoke one invite; `404 invite.not_found` |
| POST | `/v1/spaces/join` | join with a token (invite or guest, auto-detected) |
| POST | `/v1/spaces/:spaceId/guest-key` | mint the public read-only guest key → `201` (owner only, idempotent) |
| DELETE | `/v1/spaces/:spaceId/guest-key` | revoke the guest key and rotate the read key; `404 guest_key.not_found` when none is active |

## Mint and share

```bash
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/invites
# → 201
```

```json
{ "spaceId": "bafyrei…", "inviteToken": "5ZHbdx…" }
```

`inviteToken` is a base58-packed `(spaceId, invitePrivKey)`. Share the string however you like — a link, a QR code, a message. A space holds one invite at a time: a mint while it exists answers `409 invite.duplicate` and replaces nothing, so revoke the invite to mint another. The check reads this device's copy of the ACL: a mint fails when another invite reaches the ACL while it runs, or has not reached this device yet, and is safe to repeat; once the device has that invite, the repeat answers `409 invite.duplicate`. The owner and the admins mint; any other member gets `403 acl.forbidden`. The invite carries no role: it is chosen at [accept](acl.html), where an admin grants any role below `admin` and the owner alone grants `admin`. The owner's mint first makes the space shareable on the coordinator, which refuses once the owner's plan is at its [shared-spaces limit](../auth/profile.html#reading-the-accounts-limits): the call answers `409 acl.limit_reached`. The invite record itself gets the same answer on a plan that allows at most one reader and one writer, which [admits nobody beside the owner](acl.html).

The mint, the guest key and a direct add need the space on the network. For a space the coordinator does not know yet, the owner's call waits for the space's first push, up to 20 seconds, and answers `409 space.not_pushed` with the header `Retry-After: 30` when it has not landed:

```json
{"error": {"code": "space.not_pushed", "message": "the space has not reached the network yet; retry once its first push has landed", "details": {"spaceId": "bafyrei…"}}}
```

The space is the account's own and reaches the network by itself: the server tries the push again every 30 seconds, the time `Retry-After` carries. Wait that time and repeat the same call. The three share this condition, so another of them in its place answers the same code.

The 20 seconds bound that wait and nothing after it, so `409 space.not_pushed` comes within the CLI's default request timeout of 30 seconds. Once the space is on the network the call goes on whatever becomes of the request: a record that is published gets its key stored and its accounts notified. From there the call has one minute in all, and each request that publishes 30 seconds of it at most. A call cut by either fails with `503 server.unavailable`, and a record that did land then stands without its key or its notifications: an invite with a token nobody holds, for which the next mint answers `409 invite.duplicate` until it is revoked, or an added account that is a member and was not notified. A repeated add does not notify that account: it is a member, and the repeat answers `409 acl.already_member`.

A logout or a shutdown does not cancel the call. A logout waits for it up to ten seconds; a call that goes on past them holds the account until it ends, and a login to that account answers `409 auth.account_in_use` meanwhile. A shutdown waits for it up to twenty seconds, and the process then exits with the call unfinished. In both the reply can be lost.

Past the wait the call can outlast the caller: it goes on on the server for up to that minute, longer than the CLI's 30 seconds. A client whose connection ended, or that got no reply, reads the result where the space keeps it before it repeats the call:

- the invite on `GET …/invites`, with its `inviteToken` on a device of the account that minted it;
- the guest key by calling `POST …/guest-key` again, which answers the same token;
- the added accounts on the members list (`GET …/members`). Read it before repeating a direct add, and add only the accounts it does not show: a batch that names an account that is a member by then answers `409 acl.already_member`, and nobody of it is added.

With no coordinator or node in reach the three answer `503 network.unreachable`, with no `Retry-After`: repeat the same call when the device is online again. When the network requires a sync plan the account lacks, invite and guest-key writes and a member-token `POST /v1/spaces/join` answer `409 account.plan_required`.

A [child space](child-spaces.html#a-refused-child) the coordinator refused is not waited for: the mint and a direct add answer the code of its refusal.

```bash
any invite create <spaceId>
```

## Join

```bash
curl -s -X POST http://127.0.0.1:2046/v1/spaces/join \
  -H 'Content-Type: application/json' -d '{"inviteToken": "5ZHbdx…", "metadata": {"name": "Bob", "iconCid": "…"}}'
# → 202 SpaceInfo   (status "joining")
```

```bash
any join --token <invite> [--name Bob] [--icon-cid CID]
```

The join is a **request**: the SDK posts it, writes a `joining` row into the joiner's space list, and returns `202`. The row is synced, so every device of the joiner's account lists the space as `joining` and none loads it — anything that would open the space answers `409 space.not_accepted` until the verdict. Watch `GET /v1/spaces/:id` or the [live space list](../realtime/space-list.html) for `status` to flip to `active` once the owner accepts with [`POST …/acl/accept`](acl.html); a decline turns the row `deleted`. `metadata` seeds the name other members see until the joiner's encrypted [profile](../auth/profile.html) resolves. A malformed or unrecognized token returns `400 invite.invalid`; an invite token the owner revoked or replaced returns `410 invite.revoked` (a revoked guest key is not refused here); a token for a deleted space this account owns returns `409 space.deleted` or `409 acl.space_deleted`; a token from an active member, revoked or not, returns `409 space.already_member` with `details.spaceId`; a token of a [child space](child-spaces.html) whose parent this account is not a member of returns `409 acl.not_parent_member`, with no row written, and so do `409 space.parent_not_available` while the ACL of that parent is not on the network yet and `409 space.parent_deleted` when the parent is deleted or its deletion is under way; a token of a space whose owner's plan allows at most one reader and one writer returns `409 acl.limit_reached`, with no row written, when the join posts a new request: such a plan [admits nobody](acl.html), and the network refuses the request itself. A request posted before the plan dropped stands on the ACL: the join posts nothing and answers `202` with the `joining` row, and the owner's accept is refused instead.

Until accepted, the joiner can withdraw from any device of the account with `POST /v1/spaces/:spaceId/acl/cancel-join` (or `DELETE /v1/spaces/:spaceId`, which on a `joining` row is a withdrawal, not a tombstone): the row then reads `deleted` everywhere and a later join with a valid token re-requests. If the owner accepted first, or the row is no longer `joining`, the call answers `409 space.join_not_pending` — re-read `GET /v1/spaces/:id` instead of retrying.

### Join again

A space another account owns can be joined again after `DELETE /v1/spaces/:spaceId`: post a valid invite token to `POST /v1/spaces/join`. The call answers `202` with the `joining` row, on every device of the account.

- **Still a member** — deleting a joined space does not leave it, so the space loads and turns `active` with nothing for the owner to approve.
- **Removed by the owner, declined or withdrawn** — the join is a new request, and the owner accepts or declines it.

## List and revoke

```bash
curl -s http://127.0.0.1:2046/v1/spaces/$SPACE/invites
```

```json
{ "invites": [
    { "recordId": "bafyrei…", "permission": "none", "inviteToken": "5ZHbdx…" } ] }
```

Pass `recordId` to `DELETE …/invites/:recordId` to revoke one invite, or `DELETE …/invites` to revoke all in one batch.

```bash
any invite list       <spaceId>
any invite get        <spaceId> <recordId>
any invite revoke     <spaceId> <recordId>
any invite revoke-all <spaceId>
```

> **Note.** `inviteToken` on a read is the same string the mint returned, recovered from the minting account's synced custody — the ACL record itself carries only the invite public key. It is present only on the devices of the account that minted the invite; every other member gets the row without it. Treat the field as optional and offer "regenerate to get a shareable code".

## Guest key: public read-only access

```bash
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/guest-key
# → { "spaceId": "…", "inviteToken": "…" }
```

One guest identity per space, idempotent — repeated calls return the same token; owner only. Anyone holding the token joins through the regular `POST /v1/spaces/join`; the guest kind is encoded in the token and auto-detected. No join request, no approval, no per-user ACL entry: the join answers `201 SpaceInfo` (`202` while the space still loads in the background), the space loads read-only with `ownRole: "guest"`, and writes return `403 space.read_only`. An account that tracks the space outside guest mode gets `409 space.already_member`, or `202` with its `joining` row while its member request is pending.

An organization and its [child spaces](child-spaces.html#no-guest-role) have no guest key: there the mint and the revoke answer `409 acl.no_guest_role`. A [refused child](child-spaces.html#a-refused-child) answers it on a device that stores the child, and the code of its refusal on any other device.

```bash
any invite guest-key        <spaceId>
any invite guest-key-revoke <spaceId>
```

`DELETE …/guest-key` removes the guest identity from the ACL and **rotates the read key**: every guest copy stops receiving new content and flips to `status: "guest_revoked"` (the local copy stays readable). A later create mints a fresh key; old tokens die permanently.

Guests drop a space with the regular `DELETE /v1/spaces/:spaceId`. For guest spaces the delete marker is non-terminal — a later join with a valid guest token re-adds the space and re-pulls state from the network.

> **Why it matters.** Revocation is not a flag a server checks on each read. Removing a member or a guest rotates the space's read key, so ciphertext written after the rotation is unreadable to anyone holding only the old key — including the relay that stores it.

## Adding by identity instead

When you already know someone's account id you can skip the token round-trip: [`POST …/acl/add`](acl.html) puts them on the ACL directly, and the space surfaces on their side as an `invite_pending` row they accept or decline.

```bash
any invite pending                  # direct-add invites awaiting my approval
any invite accept  <spaceId>
any invite decline <spaceId>
```
