---
title: any docs
description: Documentation for any — the reactive, local-first, end-to-end encrypted database with built-in chat and editor CRDTs, and a sandboxed runtime for jobs and agents that live in your data.
---
<div class="hero">

# Any


**any is an open-source, local-first database and runtime** for AI agents and collaborative apps. Its reactive document store works alongside anyrt, a sandboxed runtime for Python programs, scheduled jobs, and autonomous workflows.

Everything lives on your devices, so people and agents read, edit, and run code offline with Mongo-style queries and live subscriptions. Sync is end-to-end encrypted, and devices can use [iroh](https://www.iroh.computer/) for peer-to-peer connections over the internet. When devices reconnect, any uses CRDTs to merge concurrent edits automatically.

**Developer preview.** APIs and data formats may change. Open source under the MIT license. [Preview status and license](understanding/preview.html).

<div class="pills"><span class="pill">local-first</span><span class="pill cyan">e2e encrypted</span><span class="pill amber">crdt</span><span class="pill magenta">mongo queries</span><span class="pill">sse live queries</span><span class="pill cyan">wasm-sandboxed programs</span><span class="pill amber">single go binary</span></div>

</div>

## Get started

The block below is the whole loop; [Install](quickstart/install.html) explains each line. A binary with nothing configured joins the **production** any-sync network — [Networks](quickstart/networks.html) if you want a sandbox.

<pre class="term"><code class="language-sh">$ export ANY_DATA_DIR="$HOME/.any-demo"
$ export ANY_INDEX_EMBEDDER=local
$ any init
<span class="out">  A new wallet was generated. Write down the recovery phrase below.
  You will NOT see it again. Anyone with this phrase owns the account.
&lt;twelve words — your only way to restore the account&gt;
{
  "accountId": "A8tR…",
  "created": true
}</span>
$ any run &
<span class="out">LISTENING 127.0.0.1:2046</span>
$ until any status >/dev/null 2>&1; do sleep 0.2; done
$ API=http://127.0.0.1:2046/v1
$ S=$(curl -fsS $API/spaces -H 'content-type: application/json' -d '{"name":"notes"}' | jq -er .id)
$ curl -fsS $API/spaces/$S/objects -H 'content-type: application/json' \
    -d '{"type":"page","initialProperties":{"any":{"name":"hello"}}}'
<span class="out">{
  "objectId": "bafyrei…"
}</span>
$ curl -fsSN $API/spaces/$S/objects/query/subscribe -H 'content-type: application/json' \
    -d '{"sort":["-modifiedAt","-id"],"limit":20}'
<span class="out">event: ready
data: {}

event: snapshot
data: {"records":[{"id":"bafyrei…","any":{"type":"page","name":"hello"},…}]}

event: changes
data: [{"versionId":"…","updated":[…]}]</span></code></pre>

<div class="tiers">
<div class="tier"><h3>Database</h3><p>Spaces of objects and datasets, typed properties, Mongo-style filters, aggregation pipelines, version history — every byte CRDT-merged and encrypted.</p><a href="database/index.html">Learn more</a></div>
<div class="tier"><h3>Sync &amp; realtime</h3><p>Windowed live queries over SSE, head-sync with peers, sync status, an ephemeral event bus, end-to-end encrypted push.</p><a href="realtime/index.html">Learn more</a></div>
<div class="tier"><h3>Runtime</h3><p>Python programs in a wasm cage with a recorded effect boundary; cron / once / event triggers pinned to a device; the bao agent.</p><a href="programs/index.html">Learn more</a></div>
</div>

## Everything

<div class="cards">
<a href="understanding/index.html"><strong>Understanding any</strong><span>Local-first, encryption, CRDT consistency, the invariants.</span></a>
<a href="quickstart/index.html"><strong>Quickstart</strong><span>Install, first space in curl, CLI, JS, Python, mobile, anyrt.</span></a>
<a href="tutorial/index.html"><strong>Tutorial</strong><span>Objects, properties, datasets, apps — four parts that build on each other.</span></a>
<a href="database/index.html"><strong>Database</strong><span>Spaces, objects, types, collections, reading & writing, aggregation, history.</span></a>
<a href="realtime/index.html"><strong>Realtime</strong><span>Subscribe, sync status, space list, event bus.</span></a>
<a href="auth/index.html"><strong>Auth & identity</strong><span>Mnemonic accounts, devices, identities directory.</span></a>
<a href="collaboration/index.html"><strong>Collaboration</strong><span>Members, invites, ACL, one-to-one spaces, bundles.</span></a>
<a href="types/index.html"><strong>Modules</strong><span>Chat, block editor, the page type, any:// links and backlinks.</span></a>
<a href="files/index.html"><strong>Files</strong><span>Encrypted attachments, durability, cache.</span></a>
<a href="search/index.html"><strong>Search</strong><span>Full-text, vector, hybrid — with a local embedder.</span></a>
<a href="notifications/index.html"><strong>Notifications</strong><span>E2E push and process progress.</span></a>
<a href="programs/index.html"><strong>Programs</strong><span>Sandboxed Python, effects, traces that replay bit-exact.</span></a>
<a href="scheduling/index.html"><strong>Scheduling</strong><span>Cron, once and event triggers as synced records.</span></a>
<a href="agents/index.html"><strong>Agents</strong><span>bao: conversations, tools, memory, connectors.</span></a>
<a href="operations/index.html"><strong>Operations</strong><span>Server lifecycle, config, networks, builds.</span></a>
<a href="testing/index.html"><strong>Testing</strong><span>e2e patterns and the kernel-fidelity harness.</span></a>
<a href="reference/index.html"><strong>Reference</strong><span>HTTP API, CLI, events, errors, config, glossary.</span></a>
</div>

## Why local-first

> **Why it matters.** A hosted backend is available exactly when its vendor is. In any every device holds the full state of every space it belongs to, every write lands locally first, and peers converge later through encrypted sync — the network is an optimisation, not a dependency. Relay nodes store ciphertext and can't read a single document.

- **Reactive** — every read has a live form: `/query` gives a snapshot, `/query/subscribe` keeps a window of results current.
- **Mongo-style queries** — `$eq`, `$in`, `$regex`, `$text`, nested paths, array matching, `$group`/`$unwind` pipelines.
- **CRDT** — concurrent edits from any number of devices merge deterministically; versions are content-addressed changes you can diff and view.
- **Built-in messenger and editor** — chat messages with reactions, mentions and read tracking; block documents with a markdown bridge; ready-made apps (wiki, journal, contacts, CRM) installed from a server catalog.
- **Runtime in your data** — programs, triggers and agent memory are records in your encrypted space, not rows in a vendor's database.

Also available as [`llms.txt`](llms.txt) for language models.
