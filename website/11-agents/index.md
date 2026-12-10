---
title: Agents & Runtime
description: Build external agents directly against the Any HTTP/SSE API, or run sandboxed Python programs, triggers, and the Bao agent inside anyrt.
group: Agents & Runtime
order: 0
aliases:
  - /programs/index.html
  - /scheduling/index.html
  - /understanding/programs-and-effects.html
---
# Agents & Runtime

Any supports agents in two complementary ways: **external agents** talking directly to the local `any` server over HTTP, Server-Sent Events, or the CLI; and **space-resident automation** running sandboxed Python programs, triggers, and the **Bao** agent inside **`anyrt`**, a companion Rust/wasm runtime whose every effect is recorded and replayable.

## Two ways to build agents

| Model | Best for | Interface |
|---|---|---|
| **External agents** | Agents driven by an IDE, orchestrator, MCP bridge, or external runner | Direct `127.0.0.1:2046/v1` HTTP + SSE + `any` CLI ([External agents](external-agents.html)) |
| **Space-resident runtime (`anyrt`)** | Programs, cron/once/event triggers, and conversational agents stored inside the user's encrypted spaces | CPython in a wasm cage (`anyrt serve` or embedded Rust crate); recorded effect boundary |

Both models read and write the exact same spaces, objects, chats, markdown documents, searches, and process bars — nothing agent-specific is baked into the `any` server.

## Space-resident layout (Bao and `anyrt`)

```
any space "bao"  (the account's agent space, encrypted, synced)
 ├── general chat           the conversation — humans and the agent post here
 │    └── bao/log/v1        agent_turns + agent_chunks (history)
 ├── bao/brain/v1           agent_memory_items + agent_job_state (memory & cursors)
 ├── bao/config/v1          agent_config (llm tiers, search providers)
 ├── bao/secrets/v1         agent_secrets (API keys, refused to guest reads)
 ├── bao/triggers/v1        agent_triggers (cron / once / event definitions)
 └── bao/runs/v1            agent_runs (one summary per run)

overlay space "agent"       programs/ + skills/ (joined read-only via anyrt)
overlay space "connectors"  linear, github, gmail, calendar, drive, sheets (programs)

each device                 trace bodies in its any server's local store, never synced
```

Every `anyrt` invocation runs CPython inside a deterministic wasmtime cage with no network sockets, no filesystem access, and no clock of its own. Every nondeterministic step — outbound HTTP, model calls, clock reads, `use()` module loads — crosses a recorded **effect boundary**, producing traces you can inspect and replay offline (`anyrt trace show`).

> **Why it matters.** Hosted agent frameworks keep threads, tools, schedules, and traces on vendor servers. In Any, conversations live in your chat, schedules live in synced CRDT records, and traces stay on your device; inference leaves the device only to the model provider you configure.

<div class="cards">
<a href="external-agents.html"><strong>External agents</strong><span>Drive Any directly over HTTP, SSE, and the CLI: discovery, markdown edits, search, chat, and processes.</span></a>
<a href="programs.html"><strong>Sandboxed programs</strong><span>Author versioned Python programs, load modules with <code>use()</code>, and publish read-only overlays.</span></a>
<a href="effects-and-limits.html"><strong>Effects, traces &amp; limits</strong><span>The host syscall boundary, deterministic replay, fuel budgets, and cooperative checkpoints.</span></a>
<a href="scheduling.html"><strong>Scheduling &amp; triggers</strong><span>Cron, once, and event triggers as CRDT records, device pins, election, and monitoring.</span></a>
<a href="bao-agent.html"><strong>Bao agent &amp; tools</strong><span>The space-resident conversation loop, <code>run_cell</code>, skills, authored tools, and quiet subagents.</span></a>
<a href="agent-data-and-memory.html"><strong>Agent data &amp; memory</strong><span>Memory distillation, dedup, auto-recall, history chunk pyramids, and every agent dataset.</span></a>
<a href="connectors-and-credentials.html"><strong>Connectors &amp; credentials</strong><span>GitHub, Linear, and Google connectors with host-held secrets and zero-token OAuth.</span></a>
<a href="progress-and-ui.html"><strong>Progress &amp; UI</strong><span>Agent chat metadata, typing indicators, process progress bars, and UI helper runs.</span></a>
<a href="embedding-and-testing.html"><strong>Embedding &amp; testing anyrt</strong><span>Embed <code>anyrt</code> in Rust or run <code>anyrt serve</code>, kernel-fidelity tests, and the scratch rig.</span></a>
</div>
