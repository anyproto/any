---
title: Search
description: A local BM25 + vector search index over every space, built from the change feed and queried through one endpoint.
order: 0
---
# Search

Every `any` server keeps a local search index — BM25 full-text plus semantic vectors — over the chats, documents, property values and runtime-dataset records of every space it holds. One endpoint, `POST /v1/spaces/:spaceId/search`, queries it in four modes; the index itself never leaves the machine.

## A first query

The server must be a search-enabled build (`make build` or a release tarball): a bare `go build` compiles search out and the only symptom is zero hits.

```sh
curl -s http://127.0.0.1:2046/v1/spaces/$SPACE/search \
  -H 'content-type: application/json' \
  -d '{"query": "zeppelin disaster", "limit": 5}'
```

```sh
any search $SPACE "zeppelin disaster" --limit 5
```

```json
{
  "hits": [
    { "scope": "chat", "objectId": "…", "dataset": "chat_messages",
      "recordId": "…", "data": "the zeppelin disaster of 1937",
      "dataTotal": 29, "score": 0.92 }
  ],
  "mode": "hybrid",
  "vectorStatus": "used",
  "scoreScale": "unit"
}
```

Hits carry identity, not full records — hydrate them with a [dataset query](../database/reading-data.html) when you need the whole row. `data` is a window of at most `maxData` runes (default 512, `-1` for the whole chunk) around the first matching term; `dataOffset` and `dataTotal` locate it in the indexed text. Long records are indexed in chunks of roughly 2000 runes; the hit is the record's best-ranked chunk (`chunk` says which), one hit per record, and `limit` counts records. Ask for `passages: N` (max 10) to get a record's next best matching chunks on `hit.passages`. A hit with `match` is an object whose name matched the query; it leads the reply.

## The shape of it

<svg class="figure" viewBox="0 0 760 198" role="img" aria-label="The space change feed is chunked in the background into index.db, feeding BM25 full-text search and optional vector ANN search fused via Reciprocal Rank Fusion plus title-first ranking at POST /search.">
<style>
.fig6 .box{fill:var(--bg1);stroke:var(--line2);stroke-width:1}
.fig6 .mod{fill:var(--bg1);stroke:var(--accent);stroke-width:1}
.fig6 .sub{fill:var(--bg2);stroke:var(--line2);stroke-width:1}
.fig6 .t{font:600 13px var(--sans);fill:var(--fg);text-anchor:middle}
.fig6 .e{font:400 11px var(--mono);fill:var(--fg3);text-anchor:middle}
.fig6 .l{font:400 11px var(--mono);fill:var(--fg2);text-anchor:middle}
.fig6 .a{stroke:var(--fg3);stroke-width:1;fill:none}
.fig6 .h{fill:var(--fg3)}
</style>
<g class="fig6">
<defs><marker id="fig6-arrow" viewBox="0 0 8 8" refX="7" refY="4" markerWidth="8" markerHeight="8" orient="auto"><path class="h" d="M0 0 L8 4 L0 8 z"/></marker></defs>
<rect class="box" x="6" y="24" width="166" height="140" rx="8"/>
<text class="t" x="89" y="50">Space change feed</text>
<text class="e" x="89" y="76">chat_messages</text>
<text class="e" x="89" y="96">editor_blocks</text>
<text class="e" x="89" y="116">objects (props)</text>
<text class="e" x="89" y="136">x-search datasets</text>

<path class="a" d="M172 94 H222" marker-end="url(#fig6-arrow)"/>
<text class="l" x="197" y="83">chunk</text><text class="e" x="197" y="110">~250 ms</text>

<rect class="sub" x="224" y="24" width="166" height="140" rx="8"/>
<text class="t" x="307" y="52">index.db</text>
<text class="e" x="307" y="70">local per space</text>
<text class="e" x="307" y="96">text · scope · hash</text>
<text class="e" x="307" y="116">vector? · pending?</text>
<text class="e" x="307" y="136">link index</text>

<path class="a" d="M390 60 H436" marker-end="url(#fig6-arrow)"/>
<path class="a" d="M390 128 H436" marker-end="url(#fig6-arrow)"/>

<rect class="box" x="438" y="34" width="136" height="52" rx="8"/>
<text class="t" x="506" y="56">BM25 FTS</text><text class="e" x="506" y="74">always available</text>
<rect class="box" x="438" y="102" width="136" height="52" rx="8"/>
<text class="t" x="506" y="124">Vector ANN</text><text class="e" x="506" y="142">when embedder on</text>

<path class="a" d="M574 60 H604 V94 H620" marker-end="url(#fig6-arrow)"/>
<path class="a" d="M574 128 H604 V94"/>

<rect class="mod" x="622" y="46" width="132" height="96" rx="8"/>
<text class="t" x="688" y="76">POST /search</text>
<text class="e" x="688" y="99">Hybrid RRF</text>
<text class="e" x="688" y="118">+ Titles first</text>
</g>
</svg>

- **Indexing** is a background consumer of each space's change feed. It never blocks writes and never touches the CRDT — the index is derived state that can be deleted and rebuilt. The same pass maintains the link index behind backlinks.
- **Full-text** search is always available, with no external dependency. New writes are searchable within about a 250 ms debounce.
- **Vector** search activates when an embedder is configured. The default, `auto`, embeds through an online API serving the same model the server also runs on the device (llama.cpp in a child process, auto-downloaded) as its fallback; `local` embeds on the device only. An unreachable embedder only pauses the vector side — full-text keeps working. See [Embedders](embedders.html).
- **Hybrid** is the default query mode: both legs fused by reciprocal rank, degrading to full-text on its own when the embedder cannot help. The reply says which mode actually ran.
- **Titles come first.** Objects whose name matches the typed words lead every hybrid and full-text reply, the last word treated as unfinished while the user types; `mode: "title"` is that block alone, the per-keystroke call for a search box. See [Titles first](full-text.html#titles-first).

> **Why it matters.** Search over an encrypted, local-first database has to run where the plaintext is — on the device. There is no server-side index to leak, and the same index works offline; with `index.embedder: local` or `none`, no indexed text or query leaves the device at all.

## What is indexed

| Content | Dataset in hits | Scope | Unit |
|---|---|---|---|
| Chat messages | `chat_messages` | `chat` | one message (text only) |
| Editor documents | the editor storage collection (`editor_blocks` or `<typeId>_<key>`) | `basic` | a ~1.5 KB window of consecutive blocks |
| Object name / description | `prop` | `basic` | one entry per built-in |
| User property values | `prop` | `props` (full-text only) | `"<prop name>: <value>"` |
| Runtime-dataset records | the dataset's own name | `basic` (or the declared scope) | one record, by its `x-search` mapping — split into ~2000-rune chunks when long |

Runtime datasets declared without an `x-search` mapping (a program's source, for one) and file bytes are never indexed.

## Filtering by host object

An objects-query `filter` in the search body restricts which objects may contribute hits — `{"any.collections":{"$nin":["bin","template"]}}` drops binned objects and templates. The filter is evaluated against the host object's current row, not against the fields of the matching chat message or runtime record.

`truncated: true` in the reply means a leg's read budget ran out under the filter before the page filled. More matches may exist: narrow the query or the filter, and never treat that short page as exhaustive. [Hybrid ranking](hybrid.html#filtering-by-host-object) has the full contract.

## Reading further

<div class="cards">
<a href="full-text.html"><strong>Full-text search</strong><span>BM25, titles first, phrases, prefixes, anchors, require/exclude, stop words</span></a>
<a href="vector.html"><strong>Vector search</strong><span>Semantic recall, the ANN index, similarity scores</span></a>
<a href="hybrid.html"><strong>Hybrid ranking</strong><span>Reciprocal-rank fusion, vectorStatus, weighting knobs</span></a>
<a href="indexing.html"><strong>How indexing works</strong><span>Chunkers, scopes, gating, removal, rebuilds, the link index</span></a>
<a href="embedders.html"><strong>Embedders</strong><span>local, ollama, openai, auto, none — and outage semantics</span></a>
</div>
