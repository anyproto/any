---
title: Architecture
description: The five-layer stack — any-store, any-sync (spaces, ACLs, change DAGs, head-sync, node roles), any-sync-sdk, the Any server, and clients.
order: 30
aliases:
  - /understanding/spaces-and-trees.html
---
# Architecture

Any is five layers, each with one job: an embedded document database, a peer-to-peer sync protocol, an SDK that turns signed changes into queryable records, the HTTP server, and whatever talks to that server. Knowing which layer owns a behavior tells you where its guarantees come from — and where its limits are.

## The stack

<svg class="figure" viewBox="0 0 760 326" role="img" aria-label="Five-layer architecture: Clients talk HTTP/JSON and SSE to a single local process containing the any server, any-sync-sdk, any-sync, and any-store; encrypted changes sync below to network nodes.">
<style>
.fig3 .zone{fill:none;stroke:var(--line2);stroke-width:1;stroke-dasharray:4 3}
.fig3 .box{fill:var(--bg1);stroke:var(--line2);stroke-width:1}
.fig3 .mod{fill:var(--bg1);stroke:var(--accent);stroke-width:1}
.fig3 .sub{fill:none;stroke:var(--line2);stroke-width:1;stroke-dasharray:4 3}
.fig3 .zt{font:500 10px var(--mono);fill:var(--fg3)}
.fig3 .t{font:600 13px var(--sans);fill:var(--fg);text-anchor:middle}
.fig3 .rowt{font:600 13px var(--sans);fill:var(--fg);text-anchor:start}
.fig3 .e{font:400 11px var(--mono);fill:var(--fg3);text-anchor:middle}
.fig3 .rowe{font:400 11px var(--mono);fill:var(--fg2);text-anchor:start}
.fig3 .l{font:400 11px var(--mono);fill:var(--fg2);text-anchor:start}
.fig3 .a{stroke:var(--fg3);stroke-width:1;fill:none}
.fig3 .h{fill:var(--fg3)}
</style>
<g class="fig3">
<defs><marker id="fig3-arrow" viewBox="0 0 8 8" refX="7" refY="4" markerWidth="8" markerHeight="8" orient="auto"><path class="h" d="M0 0 L8 4 L0 8 z"/></marker></defs>
<rect class="box" x="30" y="8" width="700" height="46" rx="8"/>
<text class="t" x="380" y="27">Clients</text>
<text class="e" x="380" y="45">Web UI · CLI · JS / Python · External agents · anyrt</text>
<path class="a" d="M380 54 V80" marker-end="url(#fig3-arrow)"/><text class="l" x="392" y="71">HTTP/JSON + SSE (127.0.0.1:2046)</text>
<rect class="zone" x="30" y="82" width="700" height="172" rx="10"/>
<text class="zt" x="44" y="100">SINGLE LOCAL PROCESS (on your device)</text>
<rect class="mod" x="44" y="108" width="672" height="30" rx="6"/>
<text class="rowt" x="60" y="127">any server</text><text class="rowe" x="196" y="127">HTTP façade · CLI · search index · event bus · markdown · catalog</text>
<rect class="box" x="44" y="144" width="672" height="30" rx="6"/>
<text class="rowt" x="60" y="163">any-sync-sdk</text><text class="rowe" x="196" y="163">CRDT records · types · collections · datasets · query &amp; subscribe</text>
<rect class="box" x="44" y="180" width="672" height="30" rx="6"/>
<text class="rowt" x="60" y="199">any-sync</text><text class="rowe" x="196" y="199">spaces · signed ACLs · change DAGs · head-sync · LAN / iroh</text>
<rect class="box" x="44" y="216" width="672" height="30" rx="6"/>
<text class="rowt" x="60" y="235">any-store</text><text class="rowe" x="196" y="235">embedded DB · Mongo filters · ACID txns · FTS + vector indexes</text>
<path class="a" d="M380 254 V278" marker-end="url(#fig3-arrow)"/><text class="l" x="392" y="270">ciphertext + signed ACL records</text>
<rect class="sub" x="30" y="280" width="700" height="40" rx="8"/>
<text class="t" x="380" y="297">Network nodes (ciphertext only)</text>
<text class="e" x="380" y="313">sync · file · consensus · coordinator</text>
</g>
</svg>

| Layer | What it owns |
|-------|--------------|
| **Clients** | Web UI, CLI, JS / Python / mobile bindings, external agents, `anyrt` — all speak HTTP/JSON + SSE. |
| **`any` server** | HTTP façade on `127.0.0.1:2046`, CLI client, search and link index, event bus, markdown bridge, bundles engine and usecase catalog, local store. |
| **any-sync-sdk** | Space / Object / record CRDT, types, collections and properties, datasets and handlers, tech space, queries and subscribe. |
| **[any-sync](https://github.com/anyproto/any-sync)** | The protocol: spaces, ACLs, object trees (signed + encrypted change DAGs), head-sync, files, nodeconf, LAN and global P2P. |
| **[any-store](https://github.com/anyproto/any-store)** | Embedded document DB: storage collections, Mongo filters, modifiers, indexes, transactions, FTS + vector indexes. |

Everything above the network layer runs inside one process on your machine. Below it sit the sync nodes — and, as [Encryption](encryption.html) explains, those nodes hold only ciphertext.

## any-store — the database

[any-store](https://github.com/anyproto/any-store) is an embedded document database. It stores anyenc documents (a binary JSON-like encoding) in storage collections, filters them with a MongoDB-style query language (`$eq`, `$in`, `$gt`, `$elemMatch`, `$regex`, `$and`/`$or`, …), mutates them with modifiers (`$set`, `$unset`, `$inc`, …), and picks indexes with a cost-based planner. It provides ACID transactions with a single writer and snapshot-isolated reads, plus BM25 full-text and vector indexes that the [search index](../search/index.html) is built on.

It has no notion of sync, peers, encryption or subscriptions. The layers above it turn a local file into a shared database.

## any-sync — the protocol

[any-sync](https://github.com/anyproto/any-sync) is the open protocol for end-to-end-encrypted, local-first collaboration. Its unit of sharing is a **space**: one access control list and every object shared under it. Its unit of data is an **object tree**: a content-addressed DAG of changes, each signed by its author and encrypted with the space's read key. Devices exchange changes; nobody exchanges "state".

### Anatomy of a space

```
space  (id = CID of the signed header + "." + replication key)
├── header        identity, timestamp, spaceType, replicationKey, seed   — cleartext
├── ACL list      chain of signed records: root → invite → join → accept → …
├── settings tree object deletions                                       — an object tree
└── object trees  one per object: chat, page, type, spaceIndex, …
    └── change → change → change   (DAG; tips are the heads)
```

- The **header** is signed at creation and hashed into the space id. It carries the `spaceType` (`any.space`, `any.techspace`, `any.onetoone`) and the `replicationKey` that decides which sync nodes are responsible for the space. Because the header is content-addressed, it never changes.
- The **ACL** is an append-only chain of records (`AclRoot`, invites, joins, accepts, permission changes, read-key rotations, removals) naming member public keys and roles (`none`, `reader`, `guest`, `writer`, `admin`, `owner`) ([ACL](../collaboration/acl.html)).
- The **settings tree** records object deletions so deletes propagate like any other change.
- **Object trees** hold the data. Every object created with `POST /v1/spaces/:id/objects` is one tree.

### Nodes and their roles

The infrastructure side is a set of nodes, each with a fixed job. The protocol is symmetric — a node runs the same code paths as a device, so every node is just another peer.

| Node type | nodeconf `types` | Responsibility |
|-----------|------------------|----------------|
| **Sync node** | `tree` | Stores and relays spaces: ACL records and object-tree changes, all ciphertext. Each space is served by several sync nodes for redundancy. |
| **File node** | `file`, `fileV2` | Stores encrypted file blocks (IPLD DAGs). Backs the durability tier of [files](../files/index.html). |
| **Consensus node** | `consensus` | Validates ACL changes: an ACL is a linked list of signed records, and a sync node asks a consensus node to confirm a new record is a conflict-free extension before accepting it. |
| **Coordinator node** | `coordinator` | Keeps the network configuration; registers spaces, tracks their status, runs the deletion log, stores invite files, and tells clients which sync nodes serve a space. |

A **network** is a nodeconf: a YAML document with a network id and a list of nodes. Which sync nodes serve a given space is computed from the space header's `replicationKey` via a consistent-hash ring; `any` embeds the production nodeconf unless configured otherwise ([Networks](../operations/networks.html)).

Because a sync node cannot decrypt changes or run queries, **every query runs on a device**; because an ACL change needs a consensus node, **changing membership requires network access** while every other write works offline.

### Three transports

Devices reach each other three ways, and all carry the same changes: through the network's sync nodes, directly over the LAN where any-sync discovers peers with mDNS, and over global peer-to-peer relays with pkarr account discovery. A device with multiple transports acts as a bridge for one that only has LAN ([Local-first](local-first.html)).

### Life of a change and head-sync

Every write (`/modify`, a chat send, a block patch) follows four steps:

1. **Author** — the SDK validates the write locally as one CRDT batch on a dataset.
2. **Sign and encrypt** — the SDK encrypts the batch under the current read key, links its `previousIds` to the current heads and `aclHeadId`, and signs it with the account key. Its CID is the `changeId`.
3. **Append and apply** — the change appends to the local tree and applies to `any-store` in one transaction; the HTTP reply returns `{versionId, changeId, recordIds}` and open subscriptions fire.
4. **Deliver** — connected sync nodes and direct peers receive the head update immediately; a periodic **head-sync round** (`syncPeriod`, ~30 s, or `POST /v1/spaces/:spaceId/sync`) exchanges hashed `(treeId, heads)` ranges to catch up any missed changes.

The **heads** of a tree are the changes nothing points to yet. Changes can arrive out of order: a tree parks unattached changes on a wait list until their parents arrive, making "modify before create" impossible. Trees that sit on their root change alone are skipped by head-sync — which is why newly minted bundle roots immediately receive an `any.name` change.

### Derived ids and space lifecycle

- **Derived ids**: a **derived object** (`spaceIndex`, or bundle roots with `derived: true`) hashes `(spaceId, changeType, payload, parentId)` with no timestamp or signature, so every device computes the same id offline ([Derived objects](../database/derived-objects.html)). The price is permanence: a derived tree cannot be deleted, and any-sync refuses a derived object as a `parentId`.
- **Create / join**: `POST /v1/spaces` signs a header, initializes the ACL root and settings tree, and writes the space row to the [tech space](tech-space.html); the coordinator learns about it on first head-sync. Joining via invite (`POST /v1/spaces/join`), direct add, or guest key delivers the read key through the ACL so the device can pull object trees ([Invites](../collaboration/invites.html)).
- **Delete**: `DELETE /v1/spaces/:id` tombstones the tech-space row (`remoteStatus=deleted`) and offloads local storage immediately; for an owned space, a background reconciler submits `SpaceDelete` to the coordinator ([Spaces](../database/spaces.html)). Derived spaces never delete; one-to-one spaces offload locally and remain re-derivable.

## any-sync-sdk — records out of changes

any-sync delivers encrypted blobs; the SDK turns them into queryable tables. It defines a change as a batch of per-record ops on a named **dataset**, applies those ops to any-store rows through a per-field version gate, and exposes queries and windowed subscriptions ([CRDTs and consistency](crdt-and-consistency.html)). It owns spaces, objects, types/collections/properties, dataset handlers (built-in, `chat`/`editor` modules, and runtime schemas), the [tech space](tech-space.html), and [version-driven re-indexing](versioning-and-reindex.html).

## The `any` server and clients

`any` wraps the SDK in one Go binary: `any run` opens the SDK and serves HTTP/JSON on `127.0.0.1:2046`, while every `any <cmd>` that works on data is an HTTP client of that server. Endpoints map 1:1 onto SDK methods, plus consumer-side features the SDK leaves to hosts: search and link indexing, the ephemeral event bus, the markdown bridge, bundles/catalog setup, the device-local store, and process reporting.

```sh
curl -fsS http://127.0.0.1:2046/v1/health
# { "status": "ok", "version": "any v0.1.2 (commit 1a2b3c4, built 2026-09-09)", "account": "A8tR…", "bootstrapping": false, … }
```

Loopback is the trust boundary: no TLS and no per-caller auth; a managed server gates lifecycle routes behind a control token ([Security model](../operations/security-model.html)). Every client — the web UI, CLI, language bindings, external agents, and the `anyrt` companion runtime — talks to this same HTTP API.
