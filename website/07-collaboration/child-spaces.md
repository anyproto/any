---
title: Child spaces
description: Organizations and the spaces created under them — the two space types, who can do what, the refusal reasons, governing a child from the parent without reading it, no guest role, rotation pending and the limits.
order: 45
---
# Child spaces

An **organization** is a space under which spaces are created: it is their **parent**, and they are its **children**. A child is a full space: its own ACL, its own read key, its own members. Membership in the parent gives no access to it. The parent's owner and admins list a child and remove its members, and the parent's owner hands it to another member or deletes it. They read a child only when they are members of it.

## The two types

| | `type` and `spaceType` | Created by |
|---|---|---|
| Organization | `any.organization` | `POST /v1/spaces` with `spaceType: "any.organization"` |
| Child | `any.organization.space` | `POST /v1/spaces` with `parentSpaceId` |

The type is in the signed, immutable [space header](../understanding/spaces-and-trees.html): a space is created as an organization, and a space of another type never becomes one. Read it from `type`, not from `spaceType`: a derived space carries there a free-text tag its application chooses. An organization is otherwise a space like `any.space`: objects, chats, files, members and invites work the same. Two things differ: it has children, and neither it nor a child has a [guest role](#no-guest-role).

Only an organization has children. A space of type `any.space`, the tech space, a [one-to-one](one-to-one.html) space, a [derived space](derived-spaces.html) and a child have none: nesting has one level.

The operator of a network switches organizations on with a child-spaces limit above zero ([`childSpaces.limit`](#limits)), and only once its nodes do not accept protocol 13, the protocol a release that does not know the two types speaks. A device on such a release then syncs nothing through the network's nodes. The limit gates the children: the network accepts an organization itself whatever the limit.

Devices of one account also sync directly, over the local network or p2p, whatever the nodes accept. A device on such a release that gets the rows that way, or got them while the nodes still accepted it, lists and opens an organization and its children as ordinary spaces and creates neither. It keeps neither `parentSpaceId` nor `refusal` of the rows it receives, and an update of that device alone does not bring them back: `parentSpaceId` returns when the space is next opened on an updated device, and `refusal` at the coordinator's next answer about that child, which a push from a device that holds it gets. It can also delete an organization with no answer from the coordinator ([Deleting](#deleting)). So every device of an account runs a release that knows organizations before the account uses them.

## Who can do what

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

> **Why it matters.** A hosted backend nests workspaces by giving the top-level admin a view of everything below. Here the parent's owner holds no read key of a child they are not a member of: the coordinator accepts their removal, ownership and delete records on their role in the parent, and the child's content stays encrypted to its own members.

## Endpoints

| Method | Path | Purpose |
|--------|------|---------|
| POST | `/v1/spaces` | with `spaceType: "any.organization"`: create an organization; with `parentSpaceId`: create a child |
| POST | `/v1/spaces/:spaceId/retry-push` | ask the coordinator now to accept a refused child |
| GET | `/v1/spaces/:spaceId/children` | the children of a parent, for its admins and owner |
| GET | `/v1/children/:childId/members` | the accounts of a child, read from the parent side |
| POST | `/v1/children/:childId/acl/remove` | remove members of a child as an admin or the owner of the parent |
| POST | `/v1/children/:childId/acl/ownership` | hand a child to one of its members: the owner of the parent, or the child's own owner |
| DELETE | `/v1/children/:childId` | delete a child for everyone: the owner of the parent, or the child's own owner |

In `/v1/spaces/:spaceId/children` the id is the parent's. The routes under `/v1/children/:childId` take the child's id alone: the coordinator reads the parent from the child's header.

## Creating an organization and a child

The parent is created as an organization:

```bash
curl -s -X POST http://127.0.0.1:2046/v1/spaces \
  -H 'Content-Type: application/json' -d '{"name": "Acme", "spaceType": "any.organization"}'
```

```json
{ "id": "bafyrei…", "name": "Acme", "status": "active", "ownRole": "owner",
  "type": "any.organization", "spaceType": "any.organization" }
```

A child names it as `parentSpaceId`:

```bash
curl -s -X POST http://127.0.0.1:2046/v1/spaces \
  -H 'Content-Type: application/json' -d '{"name": "Design", "parentSpaceId": "'$PARENT'"}'
```

```json
{ "id": "bafyrei…", "parentSpaceId": "bafyrei…", "name": "Design",
  "status": "active", "ownRole": "owner",
  "type": "any.organization.space", "spaceType": "any.organization.space" }
```

```bash
any space create --name Acme --type any.organization
any space create --name Design --parent $PARENT
```

Only the second form creates a child: `spaceType` beside `parentSpaceId` is `any.organization.space` or empty, and that type with no `parentSpaceId` is `400 request.invalid_field`. [`anySpaceType`](../database/spaces.html) beside `parentSpaceId` says what the account uses the child for, as on any space: a request that names none leaves the child without one, whatever its organization carries. A use the account's [derived space](derived-spaces.html) serves is `409 space.derived_exists` for a child too, while the device holds that space.

Both creates are local, like any other, and need no network. The caller owns the child, and nothing is written to the parent. `SpaceInfo.parentSpaceId` names the parent from then on and never changes. A member finds the children it belongs to in its own [space list](../realtime/space-list.html), by that field:

```bash
any space query --filter '{"parentSpaceId": "'$PARENT'"}' --sort -createdAt,-id --limit 100
```

The parent is an organization of the account's own list, and the call refuses what that list already shows, naming the parent in `details.parentSpaceId`:

| Status | Code | When |
|--------|------|------|
| 400 | `request.invalid_field` | `parentSpaceId` is not a space id (`details.field`) |
| 404 | `space.not_found` | the account has no such space |
| 409 | `space.deleted` | the parent is deleted |
| 409 | `space.not_accepted` | a join or an invite to the parent is not accepted yet |
| 409 | `space.parent_invalid` | the parent is not an organization: a space of type `any.space` or of any other type, a child, a derived space, a one-to-one space, the tech space |
| 403 | `space.parent_permission_denied` | the parent's live ACL (when loaded) or row shows the account's role below writer: `reader` |

Nothing is created on any of them.

```json
{"error": {"code": "space.parent_invalid", "message": "the parent is not an organization: only a space of type any.organization has child spaces", "details": {"parentSpaceId": "bafyrei…"}}}
```

A parent whose row has no `type` yet, a joined space this account has opened on no device, is not judged by the create: the coordinator refuses the child when it is first pushed, with `refusal: "parent_invalid"`.

An unloaded parent whose row has no role yet is not judged either: `ownRole` reads `none` until this device has loaded the parent (when the parent is loaded, its live ACL role is consulted directly). The coordinator checks the role when the child is first pushed. Read the role from the parent's `SpaceInfo.ownRole` (or its live members list when loaded) and offer the action to a `writer`, an `admin` or the `owner`.

## A refused child

The network accepts a child when it is first pushed. The coordinator then checks that the parent exists and is an organization, that the creator is a writer or above in it at that moment, that the parent's owner is below its child-spaces limit, and that the creator is below the network's limit of spaces for one account. A child it refuses stays a usable local space: `status` is `active`, reads and writes work, and no node holds it. `SpaceInfo.refusal` names the failed check.

| `refusal` | Cause | What ends it | What to offer |
|-----------|-------|--------------|---------------|
| `parent_permission_denied` | the account is below writer in the parent | a role of writer or above in the parent | ask an admin of the parent for the role, then retry |
| `child_limit_reached` | the parent's owner is at its child-spaces limit | a higher limit of that account, or fewer children | tell the parent's owner; retry once they have room |
| `space_limit_reached` | the account that created the child is at the network's limit of spaces for one account | fewer spaces of that account, or a higher limit | tell the user the limit is their own account's; retry once it holds fewer spaces |
| `parent_not_available` | the parent is not on the network yet: the coordinator does not know it, or cannot read its ACL | the parent reaching the network; nothing, for a parent that was deleted before it reached the network | wait, or retry to ask at once |
| `parent_deleted` | the parent is deleted, or its deletion is under way | nothing by itself; a retry, once the owner of the parent has taken its deletion back | delete the child, keep it as a local space, or retry once the parent's owner has taken the deletion back |
| `parent_invalid` | the parent is not an organization | nothing | delete the child, or keep it as a local space |

`refusal` is omitted when nothing is refused. It is synced: every device of the account reads it, also one that holds no copy of the child, and the raw rows of the [space-list stream](../realtime/space-list.html) deliver it being set and cleared. A deleted child keeps no refusal: the server clears it on a row that reads `deleted`, with no network.

Each device that holds the child asks again by itself: a minute after a refusal, then after two, four and so on, up to once an hour, and once after a restart. No device asks again by itself after `parent_invalid` or `parent_deleted`. The coordinator answers `parent_deleted` also while the deletion of the parent is pending, where a [deletion of its owner's account](../auth/accounts.html#deleting-the-account-from-the-network) holds it until that account is deleted or the request is reverted: a child refused meanwhile stays refused after the revert, until a retry. To ask at once:

```bash
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$CHILD/retry-push
any space retry-push $CHILD
```

| Reply | Meaning |
|-------|---------|
| `204` | accepted: `refusal` is cleared and the space is pushed to the nodes in the background |
| `403 space.parent_permission_denied`, `409 space.child_limit_reached`, `409 space.parent_not_available`, `409 space.parent_deleted`, `409 space.parent_invalid` | refused again; `refusal` names that check |
| `409 acl.limit_reached` | refused again for the account's limit of spaces; `refusal` reads `space_limit_reached`, and the message names that limit |
| `409 account.plan_required` | a sync plan is required to write to the network; `refusal` is unchanged |
| `409 account.deletion_pending`, `409 account.deleted` | the coordinator accepts no space of the account, and `refusal` is unchanged. `account.deletion_pending` when the [deletion state](../auth/accounts.html#deleting-the-account-from-the-network) this device keeps reads pending: revert the deletion, then call again. `account.deleted` otherwise: the account is deleted, or the device has not read a pending deletion yet, which it does every five minutes |
| `409 space.parent_not_available` with `refusal` unchanged | the parent is the account's own, or one this device does not store, and no node holds it yet: the nodes answered that they do not hold it; the coordinator was not asked, and the server asks when one does |
| `503 network.unreachable` | the coordinator could not be reached, or a node was out of reach or gave no answer about such a parent; nothing changed |
| `409 space.not_child` | the account's list shows the space has no parent |
| `409 space.not_stored` | this device has no copy of the space; a device that holds it retries the push |
| `400 request.invalid_field` | the id is not a space id |

A refused child is shared with nobody: no node holds it. On it `POST …/invites` and `POST …/acl/add` answer at once with the code of the recorded refusal, the one `retry-push` answers, on every device of the account (the refusal is on the synced row; a device that does not store the child asks the nodes for it first, and with no node in reach it answers only when the request ends): `409 acl.limit_reached` for `space_limit_reached`. `GET …/children` on it answers the same code, and so do the guest key routes (`POST` and `DELETE …/guest-key`) on a device that does not store the child. On a device that stores it, those routes and an add at `guest` answer `409 acl.no_guest_role` instead: that refusal comes first there.

A refused child that is no longer wanted is removed with `DELETE /v1/spaces/:spaceId`.

## Members of a child

A child's own admins and owner manage its members with the ordinary [ACL](acl.html) and [invite](invites.html) routes. One rule is added: only a member of the parent becomes a member of a child. The coordinator checks every way in:

```json
{"error": {"code": "acl.not_parent_member", "message": "only a member of the parent space becomes a member of a child space", "details": {"spaceId": "bafyrei…"}}}
```

| Call | `409 acl.not_parent_member` when |
|------|----------------------------------|
| `POST …/acl/add` | one of the added accounts is not a member of the parent; nobody of the batch is added |
| `POST …/acl/accept` | the joiner is not a member of the parent any more: it left the parent after it asked |
| `POST /v1/spaces/join` | this account is not a member of the parent; no row is written |
| `POST …/acl/ownership` | the new owner is not a member of the parent, whoever hands the child over |

The same calls answer `409 space.parent_not_available` while the ACL of the parent is not on the network yet, which passes by itself, and `409 space.parent_deleted` when that parent is deleted or its deletion is under way.

## No guest role

An organization and its children have no guest role: no account is a guest in one, and none has a [guest key](invites.html). A read-only member is a `reader`. In both types these calls answer `409`:

```json
{"error": {"code": "acl.no_guest_role", "message": "an organization and its child spaces have no guest role and no guest key: a read-only member is a reader", "details": {"spaceId": "bafyrei…"}}}
```

| Call | Refused |
|------|---------|
| `POST …/guest-key`, `DELETE …/guest-key` | always |
| `POST …/acl/add` | when an account is added with `guest`; nobody of the batch is added |
| `POST …/acl/permissions` | when a change is to `guest`; no change of the batch is made |
| `POST …/acl/accept` | with `permission: "guest"` |

The type of the space decides (`SpaceInfo.type`), for any caller and before its role is checked, and nothing is sent to the network. A [refused child](#a-refused-child) answers so on a device that stores it. A space of type `any.space` keeps its guest key and its guests.

The coordinator enforces the same rule: it refuses an ACL record that makes an account a guest in the two types.

## Listing the children of a parent

```bash
curl -s http://127.0.0.1:2046/v1/spaces/$PARENT/children
any space children $PARENT
```

```json
{ "children": [
    { "id": "bafyrei…", "status": "active" },
    { "id": "bafyrei…", "status": "deletion_pending" } ] }
```

The coordinator answers an admin or the owner of the parent with every child, the ones the account is no member of included. `status` is `active`, or `deletion_pending` when the child's deletion was requested and is not finished: a deleted child is listed that way until the coordinator has finished deleting it, and not at all after that. The list is read on every call and kept nowhere: no row is created for a listed child, and the call needs the network.

The type of the space is not checked. An admin or the owner of a space that is not an organization gets `{"children": []}`, and any other member `403 space.parent_permission_denied`: an empty list does not say the space can have children, `type` in its `SpaceInfo` does.

| Status | Code | When |
|--------|------|------|
| 403 | `space.parent_permission_denied` | the caller is not an admin or the owner of the space |
| 404 | `space.not_found` | the coordinator does not know the space and the account does not hold it as an active space |
| 409 | `space.not_pushed` | a parent the account has just created, until it is pushed; passes by itself. Only for a space with no `refusal` |
| 403, 409 | the refusal's code | the space is a refused child: the code `retry-push` answers, until the refusal clears |
| 409 | `space.parent_not_available` | the coordinator knows the parent and its ACL has not reached the network yet; passes by itself |
| 409 | `space.deleted` | the coordinator holds the space as deleted or in deletion |
| 503 | `network.unreachable` | the coordinator could not be reached |
| 400 | `request.invalid_field` | the id is not a space id |

## Governing a child from the parent

These calls reach a child from outside it. The caller need not be a member of the child, and the child is not added to the space list, loaded or synced. Each needs the network.

```bash
curl -s http://127.0.0.1:2046/v1/children/$CHILD/members

curl -s -X POST http://127.0.0.1:2046/v1/children/$CHILD/acl/remove \
  -H 'Content-Type: application/json' -d '{"identities": ["A6ux…"]}'

curl -s -X POST http://127.0.0.1:2046/v1/children/$CHILD/acl/ownership \
  -H 'Content-Type: application/json' -d '{"newOwner": "BcdE…", "oldOwnerPerm": "writer"}'

curl -s -X DELETE http://127.0.0.1:2046/v1/children/$CHILD
```

```bash
any child members   <childId>
any child remove    <childId> <identity>...
any child ownership <childId> --new-owner <identity> --old-owner-perm writer
any child delete    <childId> --yes
```

| Route | The network accepts it from | Effect in the child |
|-------|-----------------------------|---------------------|
| `GET …/members` | any account: it is the read of the parent's admins and owner, and the nodes serve the ACL of a space to whoever asks | none; lists the accounts of the child with role and status, and says whether a key rotation is pending |
| `POST …/acl/remove` | an admin or the owner of the parent, and nobody else: no role in the child allows it | the members lose their permissions at once; the read key is not changed; the child's owner cannot be removed, and an admin of the parent does not remove an account that is an admin or the owner of the parent |
| `POST …/acl/ownership` | the owner of the parent; the child's own owner | `newOwner`, an active member of the child and a member of the parent, becomes its owner; the previous owner stays a member with `oldOwnerPerm` (`reader`, `writer` or `admin`) |
| `DELETE` | the owner of the parent; the child's own owner | the child is deleted on the network, for all its members |

The child's own owner is accepted on the last two whatever its role in the parent, as the owner of any space changes its owner and deletes it.

`GET …/members` is how the parent side learns who is in a child: the identities to remove, and the active members one of whom can become the owner.

```json
{ "members": [
    { "identity": "A6ux…", "permission": "owner",  "status": "active" },
    { "identity": "BcdE…", "permission": "writer", "status": "active" } ],
  "rotationPending": false }
```

The rows carry no `name` and no `iconCid`: an ACL names accounts by identity, and a profile is not readable without the child's keys. Resolve a name through the parent's own [roster](members-and-roles.html) or the [identities directory](../auth/identities.html).

An account added with [`POST …/acl/add`](acl.html) is an `active` member in the ACL at once, whether it accepts the invite or declines it: `POST …/invite/decline` changes no ACL. This read does not tell the two apart, and `acl/ownership` hands the child to either; an owner that has not accepted holds the child on no device until `POST /v1/spaces/:spaceId/invite/accept`.

| Status | Code | When |
|--------|------|------|
| 503 | `network.unreachable` | no node or coordinator could be reached; nothing changed |
| 409 | `account.plan_required` | a sync plan is required to write to the network (`acl/remove`, `acl/ownership`) |
| 403 | `space.parent_permission_denied` | the network does not accept the call from this account (the table above), or an admin of the parent removes an account that is an admin or the owner of the parent |
| 409 | `acl.not_parent_member` | the new owner is no member of the parent |
| 404 | `members.not_found` | an identity is no member of the child: one of the removed, or the new owner |
| 403 | `acl.forbidden` | the child's ACL forbids the record: the child's owner or the caller among the removed identities; a new owner who is the owner already |
| 409 | `space.not_child` | the space has no parent: the account's list shows it for a space the account holds; `DELETE` also answers it for an active top-level space of another account, an organization included |
| 409 | `space.parent_not_available` | the coordinator cannot read the ACL of the child's parent, and the parent is not deleted: its ACL can reach the network later |
| 409 | `space.parent_deleted` | the parent of the child is deleted, or its deletion is under way |
| 404 | `space.not_found` | the coordinator does not know the space |
| 409 | `space.deleted` | the coordinator holds the space as deleted or in deletion; `DELETE` of such a child is done and answers `204` |
| 400 | `request.invalid_field` | the id is not a space id, an identity is malformed or listed more than once, or `oldOwnerPerm` is `none`, `guest` or `owner` |
| 400 | `request.missing_field` | no `identities`, no `newOwner`, or no `oldOwnerPerm`: the role the previous owner keeps is always named |

`acl/remove` and `acl/ownership` fail when the child's ACL changes while they run, and are safe to repeat.

A top-level space of another account, an organization included, has no parent to refuse the caller for. On it `acl/remove` and `acl/ownership` answer `403 acl.forbidden`, or `404 members.not_found` for an identity that is no account of that space, and not `space.parent_permission_denied`; `GET …/members` lists its accounts. That read answers for any space the account does not hold, so whoever knows the id of a space reads the identities and roles of its accounts, and no names.

An admin or the owner of the child removes members with the child's own [ACL](acl.html) route instead: `POST /v1/spaces/:spaceId/acl/remove` changes the read key in the same record. The child's owner transfers the ownership with `POST /v1/spaces/:spaceId/acl/ownership` as well.

## Rotation pending

A removal from the parent side is written without the child's read key, so the removed members keep the current key: they are members no longer, and read what is written until the key changes. Both sides read the state as `rotationPending`: the child's members on its roster, the parent side on the read it removes from.

```bash
curl -s http://127.0.0.1:2046/v1/spaces/$CHILD/members      # a member of the child
curl -s http://127.0.0.1:2046/v1/children/$CHILD/members    # an admin or the owner of the parent
```

```json
{ "members": [ … ], "rotationPending": true }
```

It is `true` from the removal until the child's key is changed. The parent side reads it from the ACL the nodes serve, so read it again after a removal to see whether the child rotated.

No call ends it. A device writes the key change by itself when its account is an admin or the owner of the child and the device holds the child with its read key:

- when `any` starts, for every child the device holds;
- while it runs, when the removal reaches a child that is loaded: one loaded at start, or opened by a request since;
- with the network reachable: a change that could not be published is retried for as long as the rotation is pending;
- once: when two devices write it at the same time, the network takes one record.

A device holds a child once it has loaded it: the device that created it or accepted the invite or the join, and any other device of the account after the first request that opens the space there (`GET /v1/spaces` opens every active space). A device that has only the row of the child does not rotate.

`rotationPending` reads `false` on a device once the change is applied there; the same change gives the space row a new `push.encKeyId` on the [space-list stream](../realtime/space-list.html).

When no key-holder is left in a child, the rotation cannot happen: the child has no device of an admin or the owner that holds it, and `rotationPending` stays `true`. Deleting the child with `DELETE /v1/children/:childId` is the only lever.

After a removal the network checks a change against the ACL record the change names. A change of the removed member that names a record from before the removal is valid, and the other members read it, as in any space. `any` names the head of its own copy of the ACL, so the removed member's device stops writing once that copy shows the removal.

> **Why it matters.** Removal by an ordinary admin rotates the key in the same record, because that admin holds it. The parent's admin does not, and the design keeps it that way: the removal takes effect on the ACL at once, and the cryptographic cut follows from a device that is allowed to read the space.

## Deleting

`DELETE /v1/spaces/:spaceId` and `DELETE /v1/children/:childId` are different calls.

| Call | On a child |
|------|------------|
| `DELETE /v1/spaces/:spaceId` | for the child's owner: deletes it on the network; for any other member, the parent's owner included: removes it from the account alone |
| `DELETE /v1/children/:childId` | for the parent's owner and for the child's own owner: deletes it on the network for everyone; the coordinator answers before the reply, and a copy in the account's own list then reads `deleted` |

An organization is deleted after its children, and a deleted child is one until the coordinator has finished deleting it. So delete the children, delete the parent once the list is empty, and remove each child that delete names:

```bash
curl -s http://127.0.0.1:2046/v1/spaces/$PARENT/children          # list them
curl -s -X DELETE http://127.0.0.1:2046/v1/children/$CHILD         # each active one

curl -s http://127.0.0.1:2046/v1/spaces/$PARENT/children          # later: {"children": []}
curl -s -X DELETE http://127.0.0.1:2046/v1/spaces/$PARENT          # then the parent
```

A child in deletion stays in the list as `deletion_pending` and leaves it when its deletion is final. While the list still holds one, the delete of the parent is refused and changes nothing:

```json
{"error": {"code": "space.has_children", "message": "the space still has child spaces: delete them, then delete the space", "details": {"spaceId": "bafyrei…"}}}
```

The list is the coordinator's: a child that no node holds, one the coordinator [refused](#a-refused-child) or one not pushed yet, is not in it. It is in the account's own space list, and it blocks the delete of the parent as well. The refusal then carries its id:

```json
{"error": {"code": "space.has_children", "message": "the space still has child spaces: delete them, then delete the space", "details": {"spaceId": "bafyrei…", "childSpaceId": "bafyrei…"}}}
```

```bash
curl -s -X DELETE http://127.0.0.1:2046/v1/spaces/$CHILD           # the child in details.childSpaceId
curl -s -X DELETE http://127.0.0.1:2046/v1/spaces/$PARENT          # then the parent again
```

`DELETE /v1/spaces/:spaceId` removes such a child, and the parent's delete names the next one, if there is one. The refusal with no `details.childSpaceId` is the coordinator's, for a child that is left on the network: read the list again.

That answer is given before anything is written. A child in the account's own space list refuses the delete with no network, and `details.childSpaceId` names it; otherwise the signed delete is sent on the call path, the call waits for the coordinator at most five seconds, and the coordinator refuses it for a child the account is no member of or one still in deletion, naming none.

The delete of an organization the account owns, or whose owner this device does not know, needs the network. A device does not know the owner of an organization it never loaded: the row's `ownRole` reads `none` there, also when the account is only a member of it. The row reads `deleted` and the local copy is removed only after an answer of the coordinator that settles the delete: it accepted the delete; or it does not know the space, which was never pushed; or it holds another account as the owner, and the account leaves the organization; or it holds the space as deleted or in deletion. Any other outcome, the coordinator not reached, no answer within the five seconds or a failure, is `503`:

```json
{"error": {"code": "network.unreachable", "message": "the coordinator gave no answer that settles the delete: nothing is written on this device, and the deletion can be pending on the network; repeat the call", "details": {"spaceId": "bafyrei…"}}}
```

On `409 space.has_children` nothing is changed, local or remote: make the call again once the children are gone. On `503 network.unreachable` nothing is written on this device: the row and the local copy stay. The deletion can be pending on the network all the same, when the coordinator took the delete and its answer was lost. Nothing repeats the call: repeat it. The next `204` means the delete is done: the coordinator took it, or answered that the space is in deletion already. Another `503 network.unreachable` means it still gave no answer. A delete the coordinator took that is not repeated completes by itself once the coordinator reports the space deleted. An organization whose live ACL (when loaded) or row shows the account as an admin, a writer or a reader is deleted like any [space](../database/spaces.html) the account does not own, with no network: it is removed from the account alone.

A refused delete changes nothing on the network: the parent stays an active space there. Only an account that is a writer or above in the parent and holds it as an active space creates children under it, and each new child is one more the delete waits for.

An organization can be deleted with no answer from the coordinator about its children, in three ways: by a device on a release that does not know the two types, which deletes it like any space; on this release for a row with no `type` and no role, which is deleted with no answer (the delete takes an answer of the coordinator for a row with no `type` yet that shows the account as the owner and names no parent); and while a [deletion of the account](../auth/accounts.html#deleting-the-account-from-the-network) itself is pending, when the coordinator holds the organization in deletion and answers the delete with that, and the organization is active on the network again once the account's deletion is taken back. The row reads `deleted` at once and the network delete is sent later. When the coordinator refuses it for children, the deleted row reads `refusal: "has_children"`. The children routes work on such a parent. The server sends the waiting delete again by itself, on every pass of its reconciler and after each accepted `DELETE /v1/children/:childId`; it goes through once the last child is finally deleted, and `refusal` clears.

The deletion of the account is refused the same way: `POST /v1/account/deletion` answers `409 space.has_children`, with nothing changed, while a space the account owns holds a child space of another account. `GET …/children` of each organization the account owns lists its children, and `GET /v1/children/:childId/members` names the owner of one. Delete the children of other accounts with `DELETE /v1/children/:childId`, or hand their organizations to another owner with `POST …/acl/ownership`, and ask again. The account's own children are deleted with it.

## Limits

The number of child spaces is a limit of the account that owns the parent. It is a limit of its own, apart from the shared-spaces limit, and it counts the children of all the organizations that account owns, whoever created them. The owner reads it with [`GET /v1/account/limits`](../auth/profile.html):

```json
{ "childSpaces": { "limit": 10, "fetchedAt": "2026-08-20T17:06:40Z" } }
```

A child created past it is refused with `refusal: "child_limit_reached"`. The member who created the child cannot read the owner's limit: the refusal is what they see.

The creator of a child has a limit of its own: the number of spaces the network lets one account hold, whatever their type. A child its creator pushes while at that limit is refused with `refusal: "space_limit_reached"`, and `retry-push` answers `409 acl.limit_reached`. No route reads that number.

A child's files and its member limits are charged to the owner of the child, as for any space; only the number of children is charged to the owner of the organization.

## Without the network

| Call | Offline |
|------|---------|
| create a child | works; the child is pushed when the network is back |
| a refusal | nothing is asked; the recorded reason stays |
| a pending rotation | retried until published |
| `retry-push` | `503 network.unreachable`, nothing changes; also when a node gives no answer about the child's own parent |
| `GET …/children`, `GET /v1/children/:childId/members` | `503 network.unreachable` |
| `acl/remove`, `acl/ownership` under `/v1/children` | `503 network.unreachable`; one ACL record, accepted by the network or not written |
| `DELETE /v1/children/:childId` | `503 network.unreachable`, nothing changes |
| `DELETE` of a parent the account owns, or whose owner this device does not know | `409 space.has_children` from the account's own list alone; otherwise `503 network.unreachable`, nothing is written on this device |

## Related

- [Spaces](../database/spaces.html) — creating, listing and deleting spaces, the `SpaceInfo` shape.
- [ACL](acl.html), [Invites](invites.html), [Members and roles](members-and-roles.html) — the routes the members of an organization and of a child use.
- [Space list](../realtime/space-list.html) — `type`, `parentSpaceId` and `refusal` on the raw rows.
