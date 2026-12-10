---
title: Agent data & memory
description: Distilled memory items with save-time dedup, structural auto-recall, hierarchical history rollups, and all datasets owned by the agent runtime.
order: 50
aliases:
  - /agents/memory.html
  - "/agents/agent-data.html -> #agent-datasets"
---
# Agent data & memory

Nothing agent-specific lives in the `any` server binary. Bao stores turns, chunk summaries, memory items, config, secrets, triggers, and run logs using standard [Runtime datasets](../database/runtime-datasets.html) on derived children of the `bao/v1` [Bundle](../collaboration/bundles.html) (and `bao/log/v1` on the chat bundle). Everything can be queried, subscribed to, and exported over normal `/query` routes.

## Memory and recall architecture

| Layer | Stores | Where |
|---|---|---|
| **Application data** | Tasks, notes, contacts, domain records | Space objects and datasets |
| **History** | Raw turns (`agent_turns`) and L1/L2 summaries (`agent_chunks`) | `bao/log/v1` on each chat bundle |
| **Memory items** | Distilled preferences, decisions, lessons, facts (`agent_memory_items`) | `bao/brain/v1` in agent space |
| **Model context** | Assembled boot window + auto-recall + current message | Per-turn prompt (ephemeral kernel) |

### Memory items and save dedup

`agent_memory_items` records live on the brain object (with facts about another space naming it in `context` or `tags`). Saving requires `category` (`preference`, `decision`, `lesson`, `fact`, etc.) and one-line `context`, plus optional `body`, `confidence`, `importance`, `tags`, `entities`, `keywords`, `edges`, and `validFrom`. Budget is ~1–2 durable saves per turn (skip greetings, raw chatter, or speculative episodes).

```python
c = use("agent:any@v1")
r = use("agent:recall@v1").recall(c, space)
m = use("agent:memory@v1").memory(c)
m.save_with_dedup({"category": "decision",
                   "context": "picked sqlite for the importer: simpler ops",
                   "confidence": 8}, recall=r)
# → {itemId, action} or {deduplicated: True, mergedInto: "<id>", action: "merge"}
```

`save_with_dedup` searches existing `agent`-scope memories first and asks a cheap `classify` judge to `create`, `merge` (preserving confidence/wording on machine-extracted facts and unioning tags/edges), or `supersede` (adding a `supersedes` edge).

### Recall axes and structural auto-recall

`recall@v1` exposes four read-only primitives:
- **Semantic:** `r.search(q, scopes=["agent", "history", "basic", "email"])` + `r.hydrate(hits)` over the server's [Search](../search/index.html) index.
- **Temporal:** `r.by_period(from, to)` interleaving memories, turns, and overlapping chunks.
- **Graph:** `r.neighbors(id)` combining forward relations with server [backlinks](../modules/links.html).
- **Drill-down:** Expand any chunk into child chunks/turns or follow `traceRef`.

At the start of every turn, `autorecall@v1` searches `user_message` automatically and injects top hits (excluding turns already inside the boot window, filtering below threshold, logging hits to `agent_roi_injections` and bumping `accessCount`) formatted as a synthetic `run_cell` digest so the model weighs them critically.

### History chunk pyramid & standing maintenance

Turns append to `agent_turns`. Hourly `rollup@v1` summarizes batches of 10 turns into L1 `agent_chunks` and 10 L1 chunks into L2 chunks (~11% overhead). Standing crons on the active device maintain memory:
- **Enabled by default:** `extraction@v1` (every 15 min, caps confidence at 6), `rollup@v1` (hourly), `linkgen@v1` (hourly typed edges from a fixed vocabulary).
- **Disabled by default:** `evolution@v1` (6 h), `reflection@v1` (24 h), `decay@v1` (24 h salience decay, never deletes).

Note that dedup, extraction, and summarization send their inputs to the configured LLM provider tier, while recall indexing follows the server's [Embedders](../search/embedders.html) setting (`local` keeps embeddings offline).

## Agent datasets

| Child seed | Datasets | Owner |
|---|---|---|
| `bao/config/v1` | `agent_config` (`{key, value}` synced config; seeded by `anybao.toml` `[config]`) | host (`anyrt`) |
| `bao/secrets/v1` | `agent_secrets` (encrypted `value` + `credential_request` status metadata; guest reads refused) | host (`anyrt`) |
| `bao/triggers/v1` | `agent_triggers` (`name`, `kind`, `spec`, `program`, `args`, `owner`, `enabled`, stamps) | host (`anyrt`) |
| `bao/runs/v1` | `agent_runs` (synced per-run metrics, `status`, `tokens`, `costUsd`, `triggerId`) | host (`anyrt`) |
| `bao/brain/v1` | `agent_memory_items` (scope `agent`), `agent_job_state`, `agent_roi_injections` | guest (`any@v1`) |
| `bao/log/v1` *(on chat bundle)* | `agent_turns` (`seq`, `userText`, `replies`, `traceRef`, `llm`, scope `history`), `agent_chunks` | guest (`any@v1`) |

> **Why it matters.** Because agent memory and history are ordinary runtime datasets inside your encrypted space, you can query, audit, export, or delete any item without vendor lock-in.

### Querying datasets directly over HTTP

Guest code passes store keys (like `"agent_memory_items"`) to `any@v1`. External callers resolve the derived child object (`bao/brain/v1` or `bao/log/v1`) and match the suffixed storage collection (`<typeId>_<key>`):

```sh
BRAIN_TYPE=$(curl -s "http://127.0.0.1:2046/v1/spaces/$SPACE/types?includeHidden=true" \
  | jq -er '.types[] | select(.xKey=="agent_brain") | .id')
BRAIN=$(curl -s -X POST "http://127.0.0.1:2046/v1/spaces/$SPACE/bundles/bao%2Fv1/children" \
  -H 'content-type: application/json' \
  -d "{\"seed\":\"bao/brain/v1\",\"type\":\"$BRAIN_TYPE\"}" | jq -er .objectId)
MEMORY=$(curl -s "http://127.0.0.1:2046/v1/spaces/$SPACE/datasets" \
  | jq -er '.datasets[].name | select(endswith("_agent_memory_items"))')

curl -N -X POST "http://127.0.0.1:2046/v1/spaces/$SPACE/query/subscribe" \
  -H 'content-type: application/json' \
  -d "{\"objectId\":\"$BRAIN\",\"dataset\":\"$MEMORY\",\"filter\":{\"category\":\"decision\"},\"sort\":[\"-createdAt\",\"-id\"],\"limit\":50}"
```
