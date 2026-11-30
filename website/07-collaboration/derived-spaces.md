---
title: Derived spaces
description: Per-account spaces whose id is computed from the account keys and a fixed seed. The server creates none and marks the one an account already has with its use; a derived space is permanent and belongs to its account alone.
order: 50
---
# Derived spaces

A derived space is a per-account space whose id is computed from the account keys and a fixed seed. The same account resolves the same space id on every device, with no network.

The server creates no derived space, and no route derives one: a free seed would mint a *permanent* space and invite silent seed collisions between consumers. The server knows a small registry of derived spaces, with seeds following the `any/space/<name>/v1` convention.

| Name | Purpose |
|------|---------|
| `bao` | the agent space of an account that set it up as a derived space |

## The derived agent space

A new account's agent space is a regular space whose row carries `anySpaceType: "bao"` ([Spaces](../database/spaces.html#the-accounts-agent-space)). An account whose agent space is the derived `bao` space keeps using it, and its devices find it the same way, by that value:

- **The server marks it.** When a device holds a row of the derived `bao` space with no `anySpaceType`, the server writes `anySpaceType: "bao"` on it: when the account starts, and when the row arrives from another device. It needs no network and no client call. The value and the row are the same on every device, so marking on several devices is safe. A deleted row and a row that already carries another value are left as they are.
- **No second agent space next to it.** While the device holds that space and its row carries `bao` or no value, `POST /v1/spaces` with `anySpaceType: "bao"` answers `409 space.derived_exists` and creates nothing; `details.spaceId` names the space.
- **A regular space comes first.** When the account has both a regular and a derived space with the value, the regular one is its agent space.

```bash
curl -s http://127.0.0.1:2046/v1/spaces | jq '.spaces[] | select(.derived == true)'
# → SpaceInfo, "derived": true, "anySpaceType": "bao"
```

## Permanent by design

`DELETE /v1/spaces/:spaceId` refuses a derived space with `409 space.derived_undeletable`. Because the id is deterministic, delete-and-re-derive would replace history, and the sticky deleted tombstone would wedge the well-known id for the account's lifetime. Enforcement is layered so no single device can break it:

- the server pre-checks the boot-resolved registry ids, which covers ids the account has no row for;
- the SDK refuses rows carrying the synced `derived` flag;
- its space-index handler drops `remoteStatus=deleted` writes on flagged rows arriving from any peer;
- its deletion reconciler exempts them, so a coordinator reporting a space it never saw (derived offline) does not tombstone it.

`SpaceInfo.derived` surfaces the flag.

A derived space belongs to its account alone. Invite create, the guest key and a direct add answer `409 space.derived_unshareable`.

> **Note.** A derived space is an ordinary space in every other respect — `spaceType: "any.space"`, datasets, search. Its id, its permanence and its single owner are what is special.

## Related

- [Spaces](../database/spaces.html) — creating and listing regular spaces, and the account's agent space.
- [Bundles](bundles.html) — the same derive-instead-of-create idea applied to objects inside a space.
- [Agent data](../agents/agent-data.html) — what the agent runtime stores in the agent space.
