---
title: One-to-one
description: Direct spaces between two identities, derived from both account keys — no invite, no owner — with a device-local accept/decline gate.
order: 40
---
# One-to-one

A one-to-one (direct) space is shared by exactly two identities and derived deterministically from both account keys. Both peers compute the same space id, the same immutable ACL with both as writers, and the same read key — there is no invite token and no owner handshake.

## Endpoints

| Method | Path | Purpose |
|--------|------|---------|
| POST | `/v1/spaces/one-to-one` | open (or accept, or un-decline) a 1-1 by peer identity → `201 SpaceInfo` |
| POST | `/v1/spaces/one-to-one/register-incoming` | seed a pending row from an out-of-band signal → `204` |
| POST | `/v1/spaces/:spaceId/one-to-one/accept` | accept a pending row → `200 SpaceInfo` |
| POST | `/v1/spaces/:spaceId/one-to-one/decline` | decline, synced and sticky → `204` |

The peer's identity is the `id` from their `GET /v1/account`, exchanged out of band — a link, a QR code, a shared space's [members list](members-and-roles.html).

## Reach out

```sh
curl -s -X POST http://127.0.0.1:2046/v1/spaces/one-to-one \
  -H 'Content-Type: application/json' -d '{"otherIdentity": "A5k…"}'
# → 201 SpaceInfo  (status "active", spaceType "any.onetoone")
```

```sh
any one-to-one start <otherIdentity>      # aliases: any 1-1, any direct
```

The space is derived and activated immediately — implicit self-approval. The call is idempotent, and it overrides an earlier decline of the same peer. Classify direct chats in any list on `spaceType: "any.onetoone"`.

| Status | Code | When |
|--------|------|------|
| 400 | `request.missing_field` | `otherIdentity` empty |
| 400 | `request.invalid_field` | undecodable identity, or your own (`details.reason: "self"`) |

## The state machine

Because the ACL is immutable there is nothing to accept *cryptographically*. "Approve incoming" is a local gate on whether **this device** materializes and syncs the derived space, surfaced as space statuses:

<svg class="figure" viewBox="0 0 760 288" role="img" aria-label="One-to-one state machine: peer reaches out to create one_to_one_pending, then accept moves to active or decline moves to sticky one_to_one_declined; calling POST /v1/spaces/one-to-one later reactivates it.">
<style>
.fig9 .box{fill:var(--bg1);stroke:var(--line2);stroke-width:1}
.fig9 .mod{fill:var(--bg1);stroke:var(--accent);stroke-width:1}
.fig9 .sub{fill:var(--bg2);stroke:var(--line2);stroke-width:1;stroke-dasharray:4 3}
.fig9 .stop{fill:var(--bg1);stroke:var(--amber);stroke-width:1}
.fig9 .t{font:600 13px var(--sans);fill:var(--fg);text-anchor:middle}
.fig9 .e{font:400 11px var(--mono);fill:var(--fg3);text-anchor:middle}
.fig9 .l{font:400 11px var(--mono);fill:var(--fg2);text-anchor:middle}
.fig9 .ll{font:400 11px var(--mono);fill:var(--fg2);text-anchor:end}
.fig9 .lr{font:400 11px var(--mono);fill:var(--fg2);text-anchor:start}
.fig9 .a{stroke:var(--fg3);stroke-width:1;fill:none}
.fig9 .h{fill:var(--fg3)}
</style>
<g class="fig9">
<defs><marker id="fig9-arrow" viewBox="0 0 8 8" refX="7" refY="4" markerWidth="8" markerHeight="8" orient="auto"><path class="h" d="M0 0 L8 4 L0 8 z"/></marker></defs>
<rect class="sub" x="260" y="10" width="240" height="36" rx="8"/>
<text class="t" x="380" y="33">peer reaches out</text>
<path class="a" d="M380 46 V84" marker-end="url(#fig9-arrow)"/>
<text class="lr" x="392" y="70">inbox notifier / register-incoming</text>

<rect class="box" x="190" y="86" width="380" height="50" rx="8"/>
<text class="t" x="380" y="107">one_to_one_pending</text>
<text class="e" x="380" y="125">device-local row · nothing downloaded</text>

<path class="a" d="M270 136 V186" marker-end="url(#fig9-arrow)"/>
<text class="ll" x="256" y="165">accept</text>
<rect class="mod" x="76" y="188" width="240" height="52" rx="8"/>
<text class="t" x="196" y="210">active</text>
<text class="e" x="196" y="228">materialized &amp; syncing</text>

<path class="a" d="M490 136 V186" marker-end="url(#fig9-arrow)"/>
<text class="lr" x="504" y="165">decline</text>
<rect class="stop" x="444" y="188" width="240" height="52" rx="8"/>
<text class="t" x="564" y="210">one_to_one_declined</text>
<text class="e" x="564" y="228">synced · sticky</text>

<path class="a" d="M564 240 V260 H196 V242" marker-end="url(#fig9-arrow)"/>
<text class="l" x="380" y="278">POST /v1/spaces/one-to-one {otherIdentity}</text>
</g>
</svg>

| Status | Meaning |
|--------|---------|
| `one_to_one_pending` | someone reached out; row is device-local, no storage materialized |
| `active` | materialized and syncing |
| `one_to_one_declined` | suppressed on every device of the account; never auto-resurfaces |

**Incoming.** The other side learns about a request in one of two ways: automatically, through the coordinator inbox notifier the server starts when a coordinator is configured; or out of band, by the app calling `register-incoming` with the peer's identity and an optional display hint. Either way a pending row appears.

```sh
curl -s -X POST http://127.0.0.1:2046/v1/spaces/one-to-one/register-incoming \
  -H 'Content-Type: application/json' -d '{"peerIdentity": "A5k…", "displayHint": {"name": "Alice", "iconCid": "…"}}'
# → 204, idempotent — no-op when a row already exists
```

```sh
any one-to-one register <peerIdentity> [--name ...] [--description ...] [--icon-cid CID]
```

**Accept / decline** by the pending row's space id — the server reads the peer identity off the row, so you never re-derive it:

```sh
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/one-to-one/accept    # → 200 SpaceInfo
curl -s -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/one-to-one/decline   # → 204
```

```sh
any one-to-one accept  <spaceId>
any one-to-one decline <spaceId>
```

Accept is equivalent to re-running the open call with the peer's identity and is idempotent. Decline writes a synced sticky marker; only an explicit later `POST /v1/spaces/one-to-one` with that identity un-declines.

## Discovery

There is no bespoke inbox endpoint. Pending requests are rows in the space list, hidden from the active-only default like deleted spaces:

```sh
curl -s "http://127.0.0.1:2046/v1/spaces?status=one_to_one_pending"        # snapshot
curl -s -N -X POST http://127.0.0.1:2046/v1/spaces/query/subscribe \
  -H 'Content-Type: application/json' -d '{"filter": {"spaceType": "any.onetoone", "remoteStatus": null}, "sort": ["-createdAt", "-id"], "limit": 50}'   # live
```

```sh
any one-to-one pending
```

The live window holds the direct chats with no synced status, every pending request among them: a request enters it, and an accept, a decline or a delete on any device removes its row. A row's status resolves from several fields, which `?status=one_to_one_pending` applies for you: on each change, re-read the snapshot rather than classifying raw rows.

The pending row carries the peer's display hint (`name` / `iconCid`) so a UI can render "Alice wants to chat" without syncing anything. `GET /v1/spaces/:id` on a pending row serves the row info only — it never materializes a non-active space.

## After activation

Everything else is a regular space: both members are writers, so create objects, send chat and subscribe as usual, and read the two participants through the normal members collection. Two caveats:

- Both participants report `ownRole: "writer"`, never `owner` — the ACL owner slot is a synthetic key nobody holds. Do not gate anything on owner for `any.onetoone` rows.
- A 1-1's chat is the [general chat](catalog.html#the-general-chat): both sides run the catalog setup and land on the same derived root on the first attempt — the only install shape that cannot fork when the two sides set up while apart.

> **Note.** Deletion is local-only. `DELETE /v1/spaces/:spaceId` offloads the space on this device and propagates the offload to the account's other devices, but a derived space is not node-owned and is never removed from the network; a later `POST /v1/spaces/one-to-one` re-derives and re-materializes it.
