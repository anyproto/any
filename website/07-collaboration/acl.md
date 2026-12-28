---
title: ACL
description: Owner and admin operations on a space's access-control list — accept or decline requests, change permissions, remove, add by identity, transfer ownership, stop sharing.
order: 30
---
# ACL

Every membership change is a signed record appended to the space's access-control list and verified by every peer. These endpoints write those records; the [members list](members-and-roles.html) is how you read the result.

## Endpoints

| Method | Path | Purpose |
|--------|------|---------|
| POST | `/v1/spaces/:spaceId/acl/accept` | grant a pending join request a permission |
| POST | `/v1/spaces/:spaceId/acl/decline` | decline a join request |
| POST | `/v1/spaces/:spaceId/acl/permissions` | change permissions, batched |
| POST | `/v1/spaces/:spaceId/acl/remove` | remove accounts — rotates the read key |
| POST | `/v1/spaces/:spaceId/acl/add` | add accounts by identity |
| POST | `/v1/spaces/:spaceId/acl/ownership` | transfer ownership |
| POST | `/v1/spaces/:spaceId/acl/self-remove` | leave the space |
| POST | `/v1/spaces/:spaceId/acl/cancel-join` | withdraw your own pending join request |
| POST | `/v1/spaces/:spaceId/acl/stop-sharing` | drop everyone and rotate the key |

Every successful operation returns `204 No Content`. `self-remove`, `cancel-join` and `stop-sharing` take no body. Unknown permission strings return `400 request.schema`. When the network requires a sync plan the account lacks, every ACL write answers `409 account.plan_required`.

## Accepting a join request

Pending requests appear on `GET /v1/spaces/:spaceId/members/requests`; pass a row's `recordId` as `requestRecordId`.

```bash
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/acl/accept \
  -H 'Content-Type: application/json' -d '{"requestRecordId": "bafy…", "permission": "writer"}'

curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/acl/decline \
  -H 'Content-Type: application/json' -d '{"identity": "A6ux…"}'
```

```bash
any acl accept  <spaceId> --record <recordId> [--permission writer]
any acl decline <spaceId> --identity <identity>
```

On the joiner's side the space row flips from `joining` to `active`, or to `deleted` on a decline; the owner's members list shows `active` or `declined`.

An admin accepts at any role below its own. The `admin` role is the owner's to give: an accept, a direct add or a permission change at `admin` by an admin answers `403 acl.forbidden`, and so does an admin changing or removing another admin.

A request takes no seat until it is accepted. An accept the owner's plan has no reader or writer seat for answers `409 acl.limit_reached`, and so does a permission change or a direct add that needs one. A plan that allows at most one reader and one writer admits nobody beside the owner: the coordinator then refuses every ACL record that lets an account in, whatever role it leaves the account with (an accept, a direct add, the guest key, an invite mint and a new request to join), and takes removals, read-key changes, ownership changes and `cancel-join`. Under such a plan a [`POST /v1/spaces/join`](invites.html) that posts a new request answers `409 acl.limit_reached` to the joiner, and no row is written. One whose request stands on the ACL already, posted before the plan dropped, posts nothing and answers `202`: the refusal comes when the owner accepts.

```json
{"error": {"code": "acl.limit_reached", "message": "the space owner's plan is at its limit of shared spaces, or of this space's readers or writers", "details": {"spaceId": "bafyrei…"}}}
```

## Changing permissions

```bash
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/acl/permissions \
  -H 'Content-Type: application/json' -d '{"changes": [
        {"identity": "A6ux…", "permission": "reader"},
        {"identity": "BcdE…", "permission": "admin"}]}'
```

```bash
any acl grant <spaceId> <identity> <permission>
```

Members see their own change on `SpaceInfo.ownRole` and on the [members stream](members-and-roles.html) as a `changed` frame.

## Removing members

```bash
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/acl/remove \
  -H 'Content-Type: application/json' -d '{"identities": ["A6ux…", "BcdE…"]}'
```

```bash
any acl remove <spaceId> <identity>...
```

Removal rotates the space's read key. Content written after the rotation is encrypted under a key the removed accounts never receive. On the removed account's devices the space's row turns `deleted` and the local copy is dropped; a later add reaches the account as a new invite. An identity the ACL holds no account of answers `404 members.not_found`; one listed more than once answers `400 request.invalid_field`, before anything is written.

An admin or the owner of a parent space removes members of a [child space](child-spaces.html) with `POST /v1/children/:childId/acl/remove`, without the child's read key; the rotation then follows from a device of the child's own admin or owner.

> **Why it matters.** Removal is enforced by cryptography rather than by a server refusing reads: what a removed member keeps is the ciphertext they already had, and the sync nodes cannot hand them anything newer they could decrypt.

## Adding by identity

When you hold the account id, add directly instead of passing an invite token:

```bash
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/acl/add \
  -H 'Content-Type: application/json' -d '{"accounts": [
        {"identity": "A6ux…", "permission": "writer", "metadata": {"name": "Alice"}}]}'
```

```bash
any acl add <spaceId> <identity>[,<identity>...] <permission>
```

In a [child space](child-spaces.html) only members of the parent can be added: an account outside it refuses the whole batch with `409 acl.not_parent_member`, and so do an accept of a joiner who left the parent and an ownership change to a new owner who is not a member of the parent. The three answer `409 space.parent_not_available` while the ACL of the parent is not on the network yet, which passes by itself, and `409 space.parent_deleted` when the parent is deleted or its deletion is under way.

An organization and its child spaces have [no guest role](child-spaces.html#no-guest-role): an add, a permission change or an accept that names `guest` there answers `409 acl.no_guest_role`, for the whole batch.

The whole batch lands in one ACL record, and every added account is notified through the coordinator inbox (durable, retried). On their side the space shows up as a **synced** `invite_pending` row in the space list, carrying the sender-supplied name hint. They are already full ACL members; the pending state only governs whether their device materializes the space — nothing is downloaded until accepted.

```
GET  /v1/spaces?status=invite_pending             # discover
POST /v1/spaces/:spaceId/invite/accept            # 200 SpaceInfo, or 202 while loading continues in the background
POST /v1/spaces/:spaceId/invite/decline           # 204 — synced sticky, non-terminal
```

Accept flips the synced status to active on every device and loads the space; it is idempotent and overrides an earlier decline. Decline suppresses the invite account-wide but changes nothing on the ACL — the account remains a member until it self-removes.

An add that names an account with a role in the space answers `409 acl.already_member`, for the whole batch:

```json
{"error": {"code": "acl.already_member", "message": "an account of the batch is a member of the space already: nobody of the batch is added", "details": {"spaceId": "bafyrei…"}}}
```

Nobody of the batch is added, no ACL record is sent, the space is not made shareable by the call and no member is notified again. The code covers the caller, a member, and an account whose direct-add invite is pending or declined: it is a member in the ACL from the add on. Take the accounts to add from [`GET …/members`](members-and-roles.html), and send the batch without the ones it shows. The check reads this device's copy of the ACL before any network request, so it answers with no network and for a space that is not pushed yet. An account another device added, whose record has not reached this device, is not caught by it: the network refuses that add as a record built on a stale ACL head, with another error, and the repeat answers `409 acl.already_member` once the record has arrived.

A batch that names one account twice answers `400 request.invalid_field` with `details.field: "accounts"`, and nothing is sent either. `409 acl.already_member` comes first when an account of the batch has a role in the space.

| Status | Code | When |
|--------|------|------|
| 404 | `space.not_found` | unknown space id |
| 409 | `space.not_invite_pending` | the row is not awaiting approval |
| 409 | `space.not_a_member` | the account was removed from the space after the add; the row turns `deleted` |
| 400 | `request.invalid_field` | a one-to-one row — use the [one-to-one](one-to-one.html) endpoints |

## Ownership and leaving

```bash
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/acl/ownership \
  -H 'Content-Type: application/json' -d '{"newOwner": "A6ux…", "oldOwnerPerm": "admin"}'

curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/acl/self-remove
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/acl/cancel-join
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/acl/stop-sharing
```

```bash
any acl ownership    <spaceId> --new-owner <identity> [--old-owner-perm admin]
any acl self-remove  <spaceId>
any acl cancel-join  <spaceId>
any acl stop-sharing <spaceId>
```

| Operation | Effect |
|-----------|--------|
| `ownership` | hands the owner role to `newOwner`; the previous owner keeps `oldOwnerPerm`, which is `reader`, `writer` or `admin` (`400 request.missing_field` without it, `400 request.invalid_field` for `none`, `guest` or `owner`) |
| `self-remove` | requests your own removal; your row shows `removing` until applied |
| `cancel-join` | withdraws your own pending join request: the owner's members row shows `canceled`, your space row reads `deleted` on every device of the account, and a fresh `POST /v1/spaces/join` re-requests |
| `stop-sharing` | drops every other member and rotates the read key — the space becomes private to the owner again |

`cancel-join` is the one operation that never loads the space — a pending join is never materialized — so it works from any device of the account. It answers `404 space.not_found` for a space the account has no row for, and `409 space.join_not_pending` when the row is not `joining` or the owner accepted first; a request already gone from the chain with no membership behind it is settled by the call (`204`, row `deleted`).

> **Note.** A one-to-one space has an immutable two-writer ACL, so none of these operations apply to it. "Accepting" a direct chat is a device-local decision, described on [One-to-one](one-to-one.html).
