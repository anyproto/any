---
title: Vector search
description: The semantic leg — embeddings computed on-device, an ANN index per space, and what the similarity scores do and don't mean.
order: 20
---
# Vector search

The dense leg embeds every text-bearing index document with an embedding model and answers queries by cosine similarity over an approximate-nearest-neighbour index. It gives paraphrase recall — "what did we decide about the reranker?" finds a message that never uses the word "decide" — at the cost of an embedder.

## Pinning the mode

```sh
curl -s http://127.0.0.1:2046/v1/spaces/$SPACE/search \
  -H 'content-type: application/json' \
  -d '{"query": "what did we decide about the reranker?", "mode": "vector"}'
```

```sh
any search $SPACE "what did we decide about the reranker?" --mode vector
```

`score` is the cosine similarity. Unlike `hybrid`, pure `vector` mode does not degrade: without an embedder configured it answers `400 index.no_embedder`, and while a configured embedder is unreachable — or does not embed the query within `index.search.queryEmbedTimeout`, default 5 s — it answers `503 index.embedder_unavailable`, retryable. It answers the same, until the index is rebuilt, while the model embeds at another dimension than the index ([Dimension pinning](#dimension-pinning)). The vector leg embeds the whole `query` verbatim, so `"phrases"` and `prefix*` have no effect here; `require` and `exclude` still bind every hit, because vector hits are post-filtered against the full-text index.

## How documents get vectors

Indexing and embedding are decoupled. The advance loop writes text into the index immediately, marked `pending`; a second per-space loop drains `pending` docs in batches (`index.embedBatch`, default 64), calls the embedder, writes the vectors back in one transaction, and ensures the vector index exists. So a fresh write is full-text-searchable at once and gains vector recall when its text is embedded: usually one embed round later, and on a Mac with the Neural Engine once the function for its length has loaded (see [Embedders](embedders.html)). With the local embedder no document embeds in the first two minutes after the account opens (`index.embedStartDelay`), which leaves them to sync and full-text indexing; where the Neural Engine is used the embedder loads under that delay, so the backlog can start when it ends. A search is not delayed.

<svg class="figure" viewBox="0 0 760 144" role="img" aria-label="Writes flow into advance for immediate FTS in 250 ms, mark documents pending, run through embed batch, and land in the vector index; failures return to pending to retry every 1 minute.">
<style>
.fig11 .box{fill:var(--bg1);stroke:var(--line2);stroke-width:1}
.fig11 .mod{fill:var(--bg1);stroke:var(--accent);stroke-width:1}
.fig11 .sub{fill:var(--bg2);stroke:var(--line2);stroke-width:1;stroke-dasharray:4 3}
.fig11 .t{font:600 13px var(--sans);fill:var(--fg);text-anchor:middle}
.fig11 .e{font:400 11px var(--mono);fill:var(--fg3);text-anchor:middle}
.fig11 .l{font:400 11px var(--mono);fill:var(--fg2);text-anchor:middle}
.fig11 .a{stroke:var(--fg3);stroke-width:1;fill:none}
.fig11 .h{fill:var(--fg3)}
</style>
<g class="fig11">
<defs><marker id="fig11-arrow" viewBox="0 0 8 8" refX="7" refY="4" markerWidth="8" markerHeight="8" orient="auto"><path class="h" d="M0 0 L8 4 L0 8 z"/></marker></defs>
<rect class="box" x="8" y="16" width="96" height="54" rx="8"/>
<text class="t" x="56" y="48">write</text>
<path class="a" d="M104 43 H128" marker-end="url(#fig11-arrow)"/>
<rect class="box" x="130" y="16" width="130" height="54" rx="8"/>
<text class="t" x="195" y="38">advance</text><text class="e" x="195" y="56">FTS · 250 ms</text>
<path class="a" d="M260 43 H284" marker-end="url(#fig11-arrow)"/>
<rect class="sub" x="286" y="16" width="120" height="54" rx="8"/>
<text class="t" x="346" y="38">pending</text><text class="e" x="346" y="56">awaiting vector</text>
<path class="a" d="M406 43 H430" marker-end="url(#fig11-arrow)"/>
<rect class="box" x="432" y="16" width="136" height="54" rx="8"/>
<text class="t" x="500" y="38">embed batch</text><text class="e" x="500" y="56">default 64</text>
<path class="a" d="M568 43 H592" marker-end="url(#fig11-arrow)"/>
<rect class="mod" x="594" y="16" width="158" height="54" rx="8"/>
<text class="t" x="673" y="38">vector index</text><text class="e" x="673" y="56">ANN similarity</text>

<path class="a" d="M500 70 V106 H346 V72" marker-end="url(#fig11-arrow)"/>
<text class="l" x="423" y="126">retry every 1 m on failure</text>
</g>
</svg>

A re-written record goes back to `pending`, but only if its indexed text actually changed: every doc stores a content hash, and a record that re-streams with the same text (a chat message gaining a reaction, a memory item bumping a counter) is not re-embedded. Editor documents are reconciled per window — an append re-embeds one window, not the page.

A vector lands only on the text it was embedded from. The landing transaction skips a doc whose text was rewritten while its batch was at the embedder and leaves it as the rewrite wrote it: `pending` again when the new text embeds, so a later round embeds that text. A doc deleted meanwhile stays deleted.

Some documents never get vectors by design: everything in the `props` scope, and any `prop`-dataset entry under 64 bytes. Short name-like strings land in a flat similarity band for relevant and irrelevant queries alike and would fill top-N slots without discriminating; BM25 is the right tool for labels.

## The ANN index

One vector index per space, over a `vector` field, created lazily once at least one embedded document exists (the IVF trainer needs real data). The strategy is `index.vector.mode`:

| Mode | Recall | Ingest | When |
|---|---|---|---|
| `ivfsq` (default) | ~3–4 recall@10 below exact | cheap, near-flat, physical deletes | a continuously written local index |
| `btree` / `hnsw` | ≈ exact | serial, super-linear; deletes tombstone and rebuild | read-heavy, quality-first deployments |
| `hybrid` | HNSW + RAM cache | as HNSW | as HNSW |
| `bruteforce` | exact | none | small spaces (O(N) per query) |

The default was chosen after measuring the production ingest path, not a one-shot bulk build: HNSW's per-doc graph maintenance is 15–47× slower there and the gap grows with size. Details in [Evaluation](hybrid.html#tuning-and-defaults). An existing index keeps its mode until rebuilt.

Vector search latency is a few milliseconds for both ANN modes; disk use is dominated by the stored float32 vectors, so the modes differ little there.

## Dimension pinning

The vector dimension is learned from the first successful embedding batch (or fixed with `index.vector.dim`) and pinned in the index database. A different dimension against a populated index is never mixed in: with `index.vector.dim` set, the boot removes and rebuilds the index; with the dimension learned from the model, every embed round fails until `<account-dir>/index/` is removed with the server stopped, or `index.vector.dim` names the new dimension and the server restarts. Whenever the model's output and the index disagree, `hybrid` answers full-text with `vectorStatus: "unavailable"` and `vector` answers `503 index.embedder_unavailable`, until the index is rebuilt. `index.local.dim` can truncate the default model's Matryoshka output to shrink the index. An `index.vector.dim` that is not the width the pinned local model writes — its own, or `index.local.dim` when that is smaller — fails the boot.

## Similarity scores and the floor

`index.search.minVectorSim` drops vector hits at or below a cosine cutoff before ranking; `0` (the default) keeps the built-in "> 0" noise floor only.

> **Note.** For Qwen3-Embedding a static floor is a poor noise filter. Measured on a live index, gibberish queries score ~0.6 cosine — as high as on-topic queries, and *above* real off-topic ones — so any cutoff that drops noise also drops signal. Keep `0` for Qwen3-Embedding and let [hybrid fusion](hybrid.html) plus the full-text leg do the discrimination; raise it only for a better-calibrated embedder.

## Long records

A record longer than about 2000 runes is indexed as several chunk documents, and each chunk is embedded whole, so vector recall covers the entire record; the hit shows the record's best-ranked chunk, and `passages` returns its other matching chunks. The local embedder clamps each text to `index.local.contextSize / index.local.batchDocs` tokens (default 2048 / 1; EmbeddingGemma 2 uses mean pooling, while `qwen3-embedding-0.6b` preserves the end-of-sequence token for last-token pooling) — well above a prose chunk, though a chunk of dense code or CJK text can exceed it and embed head-only. Full-text covers every chunk in full regardless.

## Errors

| Status | Code | When |
|---|---|---|
| 400 | `index.no_embedder` | `mode: vector` on a server with `index.embedder: none` (always the case on mobile) |
| 503 | `index.embedder_unavailable` | `mode: vector` while the embedder is down, the model is still downloading, or the query embedding exceeds `queryEmbedTimeout`; retry. Also while the model answers at a dimension the index does not hold ([Dimension pinning](#dimension-pinning)) |
| 409 | `index.disabled` | indexer off (`index.enabled: false`) |

Which embedders exist, and what happens when one is unreachable, is on [Embedders](embedders.html).
