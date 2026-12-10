---
title: Understanding Any
description: The three pieces in Any — an encrypted local database, sync between devices and members, and a sandboxed runtime for programs and agents — and how data flows through them.
order: 0
---
# Understanding Any

`any` is a reactive, local-first, end-to-end-encrypted database with Mongo-style queries, built-in chat and editor CRDTs, and a sandboxed Python runtime for jobs and agents that live inside your own data. This section explains the model; the quickstart gets you running in five minutes.

## The three pieces

| Piece | Component | What it does |
|-------|-----------|--------------|
| **Runtime** | anyrt | Programs in wasm, scheduled jobs, agents — talks to the database over the same HTTP API. |
| **Sync** | any-sync | CRDT changes, ACLs, head-sync, p2p LAN; nodes relay ciphertext and keys never leave devices. |
| **Database** | any-store | Local document DB: queries, indexes, live windowed subscriptions, full-text + vectors. |

**Database.** Every device runs the whole database locally. Reads are indexed queries against a file on disk; writes commit locally and return immediately. The server process (`any run`) exposes it on `127.0.0.1:2046` as HTTP/JSON with Server-Sent Events for live updates.

**Sync.** A write becomes a signed, encrypted *change* in a per-object DAG. any-sync nodes store and relay those changes to the other members of the space; devices on the same LAN also sync directly over p2p. Convergence is guaranteed by the CRDT — there is no server-side "truth" that a device must defer to.

**Runtime.** anyrt runs Python programs inside a wasm cage. Programs can only touch the world through a recorded *effect boundary*, so every run is a replayable trace, and scheduled triggers are ordinary records in the database.

## How a write flows

<svg class="figure" viewBox="0 0 760 252" role="img" aria-label="Local write commits on device through any server and any-store, returns a receipt and live SSE deltas immediately, then encrypts and relays in the background to peers.">
<style>
.fig2 .zone{fill:none;stroke:var(--line2);stroke-width:1;stroke-dasharray:4 3}
.fig2 .box{fill:var(--bg1);stroke:var(--line2);stroke-width:1}
.fig2 .mod{fill:var(--bg1);stroke:var(--accent);stroke-width:1}
.fig2 .zt{font:500 10px var(--mono);fill:var(--fg3)}
.fig2 .t{font:600 13px var(--sans);fill:var(--fg);text-anchor:middle}
.fig2 .e{font:400 11px var(--mono);fill:var(--fg3);text-anchor:middle}
.fig2 .l{font:400 11px var(--mono);fill:var(--fg2);text-anchor:middle}
.fig2 .a{stroke:var(--fg3);stroke-width:1;fill:none}
.fig2 .h{fill:var(--fg3)}
</style>
<g class="fig2">
<defs><marker id="fig2-arrow" viewBox="0 0 8 8" refX="7" refY="4" markerWidth="8" markerHeight="8" orient="auto"><path class="h" d="M0 0 L8 4 L0 8 z"/></marker></defs>
<rect class="zone" x="8" y="8" width="744" height="118" rx="10"/>
<text class="zt" x="22" y="26">ON YOUR DEVICE (instant · works offline)</text>
<rect class="box" x="22" y="42" width="126" height="66" rx="8"/>
<text class="t" x="85" y="68">Client</text><text class="e" x="85" y="88">POST /modify</text>
<path class="a" d="M148 75 H192" marker-end="url(#fig2-arrow)"/>
<rect class="mod" x="194" y="38" width="286" height="74" rx="8"/>
<text class="t" x="337" y="59">any server</text>
<text class="e" x="337" y="79">1. validate · 2. append DAG</text>
<text class="e" x="337" y="96">3. any-store · 4. emit SSE</text>
<path class="a" d="M480 75 H528" marker-end="url(#fig2-arrow)"/><text class="l" x="504" y="66">fast</text>
<rect class="box" x="530" y="42" width="208" height="66" rx="8"/>
<text class="t" x="634" y="63">Reply + live SSE</text>
<text class="e" x="634" y="81">{versionId, changeId}</text>
<text class="e" x="634" y="97">+ added / updated deltas</text>
<path class="a" d="M337 112 V154" marker-end="url(#fig2-arrow)"/><text class="l" x="424" y="140">encrypt + sign (async)</text>
<rect class="zone" x="8" y="156" width="744" height="88" rx="10"/>
<text class="zt" x="22" y="174">BACKGROUND SYNC (ciphertext only)</text>
<rect class="box" x="42" y="184" width="260" height="48" rx="8"/>
<text class="t" x="172" y="204">any-sync · LAN · iroh</text><text class="e" x="172" y="222">relay ciphertext · zero read keys</text>
<path class="a" d="M302 208 H392" marker-end="url(#fig2-arrow)"/><text class="l" x="347" y="200">heads</text>
<rect class="box" x="394" y="184" width="324" height="48" rx="8"/>
<text class="t" x="556" y="204">Other devices &amp; members</text><text class="e" x="556" y="222">decrypt → CRDT merge → local SSE</text>
</g>
</svg>

Steps 1–4 happen on your machine, online or not. The background leg runs whenever a peer is reachable. The reply to a write carries the change's ids, never the record body — you read state back through a query or a subscription, which is also where remote changes arrive.

## How a read flows

Reads never leave the device. `POST /v1/spaces/:id/query` runs a filter/sort/limit against the local store and returns a snapshot; `POST /v1/spaces/:id/query/subscribe` returns the same snapshot and then streams `added` / `updated` / `removed` deltas for as long as the connection stays open. See [Reading data](../database/reading-data.html) and [Subscriptions](../realtime/subscribe.html).

## Vocabulary

| Term | Meaning |
|------|---------|
| **Account** | An identity derived from a BIP-39 mnemonic. One server process serves one account. |
| **Space** | The unit of sharing and permissions: an encrypted container of objects with its own ACL and members. |
| **Object** | A content-addressed DAG of changes. Holds property values plus zero or more datasets. |
| **Dataset** | A named storage collection of records on an object (`chat_messages`, `editor_blocks`, a runtime dataset's `<typeId>_<key>`, …). |
| **Type** | What an object is — exactly one, in `any.type`: its properties, its layout, and the parts whose datasets the object takes. |
| **Collection** | What an object is filed under — any number, in `any.collections`: property definitions only. |
| **Module** | The server code that serves a kind of dataset — `editor` blocks, `chat` messages, generic `records` — for every type whose part declares it. |
| **Change** | One signed, encrypted write appended to an object's DAG. Its CID is the `changeId`. |
| **Program** | Python code stored in a space and executed by anyrt inside the effect boundary. |
| **Trigger** | A record describing when to run a program: cron, once, or on an event. |

<div class="cards">
<a href="preview.html"><strong>Preview status &amp; license</strong><span>Developer preview guarantees, MIT license, and offline vs network boundaries.</span></a>
<a href="local-first.html"><strong>Local-first</strong><span>Offline is the normal case; sync is how devices catch up.</span></a>
<a href="encryption.html"><strong>Encryption</strong><span>What nodes see, what they don't, and where the keys come from.</span></a>
<a href="architecture.html"><strong>Architecture</strong><span>The five-layer stack, node roles, space trees, head-sync, and space lifecycle.</span></a>
<a href="crdt-and-consistency.html"><strong>CRDTs and consistency</strong><span>Per-path LWW on DAG order, ops, handlers, tombstones, and versus transactions.</span></a>
<a href="zen-of-any.html"><strong>The zen of any</strong><span>The invariants the API keeps, and why.</span></a>
<a href="tech-space.html"><strong>The tech space</strong><span>The account's private space: the space list, devices, profile, account-scoped values, mirrors.</span></a>
<a href="versioning-and-reindex.html"><strong>Versioning and re-index</strong><span>Handler versions, rebuilding rows from the DAG, why there are no migrations, index generations.</span></a>
</div>
