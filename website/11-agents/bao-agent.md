---
title: Bao agent & tools
description: The space-resident Bao conversation loop — message model, run_cell and bash execution, ceilings and steering, built-in tools, skills, and quiet subagents.
order: 40
aliases:
  - /agents/conversations.html
  - "/agents/tools.html -> #tools-and-skills"
  - "/agents/subagents.html -> #subagents"
---
# Bao agent & tools

A Bao conversation turn is an invocation of the guest program `toolcaller@v1`. Because the entire turn — prompt assembly, LLM calls, Python cell execution, chat replies, and turn persistence — runs inside `anyrt`'s wasm cage, every conversation can be inspected and replayed bit-exact (`anyrt trace show`).

Each run shares a persistent Python kernel across its tool cells and discards it on exit; subsequent turns rebuild context from synced database records ([Agent data & memory](agent-data-and-memory.html)).

## The message model and adapters

Adapters in `llm@v1` translate a provider-neutral turn structure into provider wire formats:

```python
Message  = {role: "user"|"assistant", parts: [Part]}
Part     = Text{text}
         | ToolCall{id, name, args}          # name is "run_cell" (or "bash")
         | ToolResult{call_id, content, is_error}
         | Thinking{text?, provider_state?}  # opaque, round-tripped
         | File{media_type, data, name?}     # image, PDF, or text in the turn
LLMReply = {parts: [Part], stop: "done"|"tool"|"length", usage: Usage}
Usage    = {in, out, cacheRead, cacheWrite}
```

- `anthropic`: round-trips thinking blocks verbatim and places prompt-cache breakpoints after the system block and conversation tail.
- `openai-compat`: serves OpenAI, OpenRouter, Gemini, DeepSeek, Groq, Together, vLLM, llama.cpp, and Ollama `/chat/completions` endpoints, surfacing `cached_tokens` in `usage.cacheRead`.
- Tiers (`codegen`, `classify`, `vision`) resolve via `config.get` (`llm.tier.*`), while credential refs inject API keys on the host *after* the request is recorded.

## The turn loop: `run_cell` and `bash`

The model acts through `run_cell(code)` (plus `bash`, binding `sh.last`, in builds enabled with shell effects):

```
drain mailbox → llm.chat → stop?
  tool   → execute cell ("cell" span) → digest → append ToolResult → loop
  done   → post final reply (agent.done: true), persist turn, exit
  length → prompt concise wrap-up text, post summary
```

Interim assistant prose posts as `done: false` progress bubbles; cell exceptions return as `is_error` tool results for self-correction. Each cell digest returns numbered `print()` outputs, last value, grouped side effects (`name ×count`, mutations/failures marked `#seq`), and `values.get("<cell>", i)` stubs for oversized outputs (plus batching hints past 3 sequential calls).

### Prompt assembly

The system prompt combines `_soul` (verbatim identity), system skills, user skill headers, tool docstrings + one-line `@span` summaries, configured overlays, memory categories, and runtime context (`promptFingerprint` and `soulFingerprint` are saved on every turn). Conversation context stacks:
1. **Boot window (`history@v1`):** newest raw turns, then L1/L2 summaries up to 25% of context.
2. **Auto-recall (`autorecall@v1`):** topical memory/history hits injected as a synthetic `run_cell` call so the model weighs them as evidence.
3. **Current message:** timestamp plus optional UI `context` (`currentUserSpace`).

### Ceilings, steering, and persistence

| Control | Behavior |
|---|---|
| `maxTurns` (300) / `maxTokensTotal` (1M) / 85% context | triggers a final wrap-up turn |
| Mid-run user chat message | drained from mailbox between turns and injected before next `llm.chat` |
| Soft break (`control: {kind: "break"}` or `POST /break/:runId`) | triggers wrap-up at next drain; escalates to hard break after 20 s |
| Hard break | interrupts guest on next epoch tick, posts `Stopped.`, marks turn interrupted |

Turn summaries persist to `agent_turns` (`bao/log/v1` under the general chat bundle) carrying `traceRef`; full trace bodies remain device-local (`anyrt trace ls --addr http://127.0.0.1:2046 --program toolcaller`). Loop programs (`toolcaller@v1`, `llm@v1`, `history@v1`, `autorecall@v1`) ship in the `agent` overlay — customizing the loop is just deploying a program.

> **Why it matters.** Lean turn records and summaries sync across your devices, while heavy trace bodies stay local on the device that executed the run — keeping synced spaces fast without sacrificing full replayability.

## Tools and skills

Aside from `run_cell` / `bash`, capabilities are Python programs loaded with `use()`. Any module marked `__any_tool__ = True` enters the prompt as its docstring plus `name(sig) [kind] — summary` lines for public `@span` methods (`agent:name@vN` pins the overlay explicitly, unqualified `name@vN` checks the working space first).

| Program | Tool | Purpose |
|---|---|---|
| `any@v1` | yes | Read/write spaces, objects, types, properties (by `xKey`), and datasets |
| `llm@v1` | yes | Sub-calls in neutral format plus `read(file, prompt)` for images/PDFs |
| `config@v1` | yes | Agent config (`llm.tier.*`, `search.provider.*`) |
| `memory@v1` | yes | Brain facade (`save_with_dedup`) |
| `recall@v1` | yes | Semantic, temporal (`by_period`), graph (`neighbors`), and `hydrate` recall |
| `history@v1` | yes | Conversation turns, chunks, and boot window |
| `subagent@v1` | yes | Delegate a bounded task to a quiet child loop |
| `webSearch@v1` | yes | Grounded web search with cited URLs |
| `deepResearch@v1` | yes | Multi-step web research persisted as pages |
| `enrich@v1` | yes | Draft sourced proposals from transcripts for user review |
| `miniapp@v1` | yes | Create and manage HTML/JS Mini Apps |
| `programs@v1` | yes | Create, patch, update, or delete agent-authored programs |
| `progress@v1` | yes | Account-wide progress bars backed by the process registry |
| `status@v1` | yes | Update the agent's status bar phrase (`bao.status`) |
| `toolcaller@v1`, `autorecall@v1`, `ui@v1`, `remind@v1` | no | Conversation loop, auto-recall, UI helper dispatch, `once` reminder payload |
| `extraction@v1`, `rollup@v1`, `linkgen@v1`, `evolution@v1`, `reflection@v1`, `decay@v1` | no | Standing background crons for memory extraction and history rollups |

Service integrations (GitHub, Linear, Gmail, Calendar, Drive, Sheets, Granola, Attio, Figma, Intercom) ship in the `connectors` overlay ([Connectors & credentials](connectors-and-credentials.html)).

- **Skills:** `_`-prefixed system skills (`_soul`, `_core`, `_any`, `_memory`, `_space_context`, `_meta_skill`, `_gmailSync`, plus `_coding` when `shell` is built) load automatically and can be shadowed in the working space. User skills (`agent_skill` objects) appear by title + one-line description until fetched via `c.get_markdown(space, skill_id)`.
- **Agent-authored programs (`programs@v1`):** `create_program` / `edit_program` / `update_program` / `delete_program` enforce deploy's docstring, AST, `@span`, and import rules plus a post-save `use()` probe, refuse shadowing overlay exports, and never expand sandbox privileges.

## Subagents

`subagent@v1.delegate(space, task, opts=None)` runs `toolcaller@v1` synchronously in **quiet mode**: fresh context (task prompt only — no chat history, no auto-recall, no `_soul`), no interim chat bubbles, no `agent_turns` record, default `maxTurns: 30` (overridable via `opts` alongside `maxTokensTotal`, `tier`, `agentName`), nested cleanly inside the parent's trace under a `subagent.delegate` span:

```python
sa = use("agent:subagent@v1")
out = sa.delegate(space,
    "Survey every object of type `task` with status open in space 'dev'. "
    "Report: count, the five oldest by createdAt, and any unassigned task.")
# out → {"report": "…", "stop": "done", "turns": …, "tokens": …}
```

Use `subagent@v1` to isolate noisy multi-object scans inside a single space (`deepResearch@v1` suits slow multi-page web synthesis). Note that `subagent.delegate` is sequential and does not drain the parent's mailbox mid-call (`break` or injected messages apply once control returns to the parent).
