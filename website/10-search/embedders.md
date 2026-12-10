---
title: Embedders
description: The five index.embedder settings — auto, local, ollama, openai, none — their prerequisites, and what happens when one is unreachable.
order: 50
---
# Embedders

An embedder turns index documents and queries into vectors for the [semantic leg](vector.html). `index.embedder` picks one; the default needs no configuration at all, and no embedder can ever break indexing or full-text search.

## The options

| `index.embedder` | What runs | Needs |
|---|---|---|
| `auto` (default) | the local model alone until `index.openai.apiKey` is set; with a key, an online OpenAI-compatible API as primary and the local model as fallback — same model both ways, and indexed text and search queries go to the online API | nothing in a build with the local embedder (its model auto-downloads); without one, a key, or the index is full-text only |
| `local` | llama.cpp in a child process of the server, no external service | a build with the local embedder (`make build`, a release tarball, or `go install -tags llamacpp`); the llama.cpp shared libraries next to the binary; a system `libffi` on Linux |
| `ollama` | a local Ollama server's `/api/embed` | Ollama running (default `http://localhost:11434`, model `embeddinggemma`) |
| `openai` | any OpenAI-compatible `/embeddings` endpoint | `index.openai.{baseUrl, model, apiKey}` |
| `none` | no embedder — the index is full-text only | — |

> **Note.** An embedder reads the text it embeds. `openai`, and `auto` once it has a key, send the text of every indexed document and every search query to `index.openai.baseUrl`; `ollama` sends them to the Ollama server. `local` keeps them on the device.

```yaml
index:
  embedder: local
```

```sh
ANY_INDEX_EMBEDDER=none any run      # FTS-only server
```

Switching from `none` to an embedder later is not a rebuild: on the next start every document the embedder would have taken (not `props` scope, no `prop` entry under 64 bytes) that has no vector is queued for embedding, and search gains the vector leg as the queue drains (`index.embed.<spaceId>` on the process view).

## `local` — llama.cpp in a child process

The default model is **EmbeddingGemma 2 (Q8_0)**: 768-dimensional, mean pooling, L2-normalized vectors, with task prompts on queries and documents (document prompts include the object name). The sha256-pinned GGUF (310 MB) downloads into `<data-dir>/models/` on first boot without blocking startup, reporting progress in logs and as the `index.model_download` [process](../realtime/processes.html).

While downloading, semantic search reports unavailable and FTS stays responsive. Multi-account processes under one data dir coordinate the download via an OS lock on `models/<model>.gguf.lock`: idle transfers abort after 2 minutes for retry, and if two full transfers fail checksum verification, downloads halt until the next server start.

Decoding runs out-of-process, never inside the main server. On the first embed call (or on Apple Silicon with Neural Engine support when documents wait at boot), the server spawns its own binary as an `any run embedder` child communicating over stdin/stdout (one shared child across spaces, pure Go bindings loading `index.local.libDir`, default `<exe-dir>/llamacpp`).

The model stays unloaded until the child starts (mmapping the model plus ~200 MB of context) and shuts down after 5 minutes of idle time to free memory — staying resident on Neural Engine Macs across active document batches and function loads. Respawn takes roughly a second from page cache.

The child exists so a llama.cpp fault costs a round of embedding, not the server: a GPU device loss or an internal assertion kills only the child, the batch's documents stay `pending`, and the next round respawns it (with backoff). A frame that outlives `requestTimeout` counts as the same fault — a wedged GPU stops answering rather than failing. A search query takes the child ahead of queued document batches, so a busy re-index delays it by at most the decode in flight, and the child runs at lower scheduling priority (`niceness`) so a full re-index yields to interactive work.

Key `index.local.*` options (see [Configuration reference](../reference/config.html#search-index-index) for the complete schema including `dim`, `threads`, `requestTimeout`, `niceness`, and prompt overrides):

| Key | Default | Purpose |
|---|---|---|
| `local.model` | `""` | pinned model (`embeddinggemma-2` or `qwen3-embedding-0.6b` when `auto` has an API key); changing it rebuilds the index |
| `local.modelPath` | `""` | air-gapped GGUF path; skips automatic downloads |
| `local.libDir` | `<exe-dir>/llamacpp` | location of the llama.cpp shared libraries |
| `local.gpuLayers` | absent | absent offloads all layers on Metal/Vulkan; `0` forces CPU |
| `local.neuralEngine` | `auto` | `auto` uses Apple Neural Engine on macOS 15+ Apple Silicon for `embeddinggemma-2`; `on` requires it; `off` uses llama.cpp alone |
| `local.contextSize` / `batchDocs` | `2048` / `1` | token budget shared across `batchDocs` documents per decode |

**GPU offload** is automatic: the bundles carry Metal (macOS arm64) and Vulkan (Linux, Windows — NVIDIA/AMD/Intel) backends alongside the CPU variants, and a backend whose driver is missing simply does not register. Full offload of the default model takes ~2 GB of VRAM; set `gpuLayers: 0` if the embedder should not have it. CUDA/ROCm builds are not bundled — point `libDir` at your own llama.cpp build to use them.

**The Neural Engine** accelerates `embeddinggemma-2` on Apple Silicon Macs (macOS 15+, excluding VMs where `auto` stays on llama.cpp). The Core ML package provides 128-, 256-, 512-, 1,024-, and 2,048-token functions: each document uses the smallest loaded function that fits, while longer documents or queries whose function isn't loaded fall back to llama.cpp.

- **Packaging & warm-up:** Core ML files and licenses download once beside the model cache and compile locally. Document embedding waits up to 30 minutes for the download and 10 minutes per loading function; queries never wait. The 128-token function stays resident for queries, while larger functions unload 5 minutes after last use (all five loaded concurrently take ~2.0 GB wired memory alongside llama.cpp, or 1.4 GB up to 1,024 tokens).
- **Failure fallback:** Any function that fails to load or predict falls back to the next larger function or llama.cpp for the lifetime of that child process, regardless of `contextSize`.

```yaml
index:
  embedder: local
  local:
    model: embeddinggemma-2
    neuralEngine: "off"   # llama.cpp alone
```

`any debug neural-engine` reports, without a server, where Core ML plans each function on the Mac it runs on and how fast the function loads and predicts. A function that fails to load, or whose predictions keep failing, is dropped for as long as that embedder child runs, and the next larger function, or llama.cpp when none is left, takes its texts, whatever `contextSize` is set to; the next child loads it again. A bulk index of mixed lengths keeps all five functions loaded at once, about 2.0 GB of wired memory next to llama.cpp (1.4 GB when no text passes 1,024 tokens).

Platform notes: only builds with `-tags llamacpp` carry the local embedder; without it `local` fails at boot ([Builds and CI](../operations/builds-and-ci.html)). Linux needs a loadable system `libffi.so.8` (on NixOS use the repo's `nix develop` shell); macOS bundles it. Mobile builds have full-text search and force vector search off; they never construct an embedder, even when the configuration names one.

## `auto` — online primary, local fallback

No provider ships with the binary, so a fresh install's `auto` is the local model and nothing leaves the device. Point `index.openai.baseUrl` at any OpenAI-compatible `/embeddings` host and set `index.openai.apiKey` (`ANY_INDEX_OPENAI_BASE_URL` / `ANY_INDEX_OPENAI_API_KEY`), and `auto` prefers the online API for speed and falls back to the local model during an outage through a circuit breaker (repeated failures skip the primary for a cooldown, then re-probe), so vector search stays fresh instead of pausing. A semantic query gives the primary half of the remaining timeout budget so the local fallback still has time to answer.

> **Note.** Both sides must be the **same embedding model** — the index holds one vector space and one dimension, and mixing models yields incoherent similarity. The supported pairing is one model served two ways: the local Qwen3-Embedding-0.6B, which `auto` runs locally once a key is set, and a host that serves the same model; a key with another `index.local.model` is refused at boot. `index.openai.model` defaults to that model's common name, `Qwen/Qwen3-Embedding-0.6B`; override it only when your provider spells the same model differently. A provider serving a different model is not a fallback pair but a second, incompatible vector space. fp16-versus-Q8 drift is negligible.

## `ollama` and `openai`

```yaml
index:
  embedder: ollama
  ollama:
    url: http://localhost:11434
    model: embeddinggemma
```

```yaml
index:
  embedder: openai
  openai:
    baseUrl: https://api.openai.com/v1
    model: text-embedding-3-small
    apiKey: sk-…            # sent as Bearer, never logged
```

`index.embedConcurrency` embeds several batches in parallel — the throughput win for online APIs (default 4 for `openai` and for `auto` with a key, 1 for `local`, which serializes internally anyway). `index.embedBatch` (default 64) is the documents per request.

## Outage semantics

There is no boot-time probe. Whenever an embedder is *configured*, text-bearing documents are marked `pending` regardless of reachability, so:

- an outage — at boot or mid-run — freezes only the vector side; full-text indexes and answers normally;
- when the embedder returns, the next embed round (nudged by a page, or the 1-minute retry tick) drains the queue automatically;
- `hybrid` queries degrade to full-text with `vectorStatus: "unavailable"`; `vector` queries answer `503 index.embedder_unavailable`;
- the vector dimension is learned from the first successful batch (or `index.vector.dim`) and pinned in the index database — a configured dimension that contradicts a populated index makes the boot remove and rebuild the index (one warning in the server log); a dimension learned from a new model fails every embed round until `<account-dir>/index/` is removed with the server stopped, or `index.vector.dim` names it and the server restarts. An `index.vector.dim` that is not the width the pinned local model writes fails the boot. Switching between the pinned local models, changing a pinned model's document prompt or pooling, or changing a network embedder's model rebuilds the index at boot. An unnamed GGUF leaves no record in the index, so a change from one to another, or from one to Qwen3 or a network embedder at the same dimension, is not detected — remove the index by hand, never mix vectors from two models.

"Model still downloading" and "GPU died mid-run" both ride the same path: affected documents stay `pending`. A child that crashes with GPU offload active also moves the server to CPU decoding for the rest of the run; the next start tries the GPU again, so a driver fix recovers on its own.

To skip the download, point `index.local.modelPath` at an existing compatible GGUF; to run with no model at all, `index.embedder: none` keeps full-text search working.
