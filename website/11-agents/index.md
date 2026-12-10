---
title: Agents & Runtime
description: Build external agents directly against the Any HTTP/SSE API, or run sandboxed Python programs, triggers, and the Bao agent inside anyrt.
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

<svg class="figure" viewBox="0 0 760 278" role="img" aria-label="External agents connect directly over HTTP and SSE while anyrt runs CPython inside a wasm cage behind a recorded effect boundary; both access the any server and encrypted spaces plus device-local trace storage.">
<style>
.fig7 .zone{fill:none;stroke:var(--line2);stroke-width:1;stroke-dasharray:4 3}
.fig7 .box{fill:var(--bg1);stroke:var(--line2);stroke-width:1}
.fig7 .mod{fill:var(--bg1);stroke:var(--accent);stroke-width:1}
.fig7 .sub{fill:var(--bg2);stroke:var(--line2);stroke-width:1}
.fig7 .zt{font:500 10px var(--mono);fill:var(--fg3)}
.fig7 .mt{font:600 12px var(--sans);fill:var(--cyan);text-anchor:middle}
.fig7 .t{font:600 13px var(--sans);fill:var(--fg);text-anchor:middle}
.fig7 .e{font:400 11px var(--mono);fill:var(--fg3);text-anchor:middle}
.fig7 .l{font:400 11px var(--mono);fill:var(--fg2);text-anchor:middle}
.fig7 .a{stroke:var(--fg3);stroke-width:1;fill:none}
.fig7 .h{fill:var(--fg3)}
</style>
<g class="fig7">
<defs><marker id="fig7-arrow" viewBox="0 0 8 8" refX="7" refY="4" markerWidth="8" markerHeight="8" orient="auto"><path class="h" d="M0 0 L8 4 L0 8 z"/></marker></defs>
<rect class="box" x="8" y="16" width="232" height="66" rx="8"/>
<text class="t" x="124" y="39">External agents</text>
<text class="e" x="124" y="57">IDE · CLI · background scripts</text>
<text class="e" x="124" y="72">direct 127.0.0.1:2046/v1</text>
<path class="a" d="M240 49 H306" marker-end="url(#fig7-arrow)"/><text class="l" x="273" y="40">HTTP+SSE</text>

<rect class="zone" x="8" y="102" width="232" height="162" rx="10"/>
<text class="zt" x="22" y="120">ANYRT (wasm cage)</text>
<text class="e" x="124" y="140">CPython · no sockets / fs / clock</text>
<rect class="mod" x="22" y="152" width="204" height="96" rx="8"/>
<text class="mt" x="124" y="174">Recorded Effect Boundary</text>
<text class="e" x="124" y="195">LLM calls · HTTP · clock</text>
<text class="e" x="124" y="212">use() loads · replayable trace</text>
<text class="e" x="124" y="232">anyrt serve / Rust crate</text>
<path class="a" d="M240 198 H306" marker-end="url(#fig7-arrow)"/><text class="l" x="273" y="189">HTTP+SSE</text>

<rect class="mod" x="308" y="16" width="110" height="248" rx="8"/>
<text class="t" x="363" y="128">any</text>
<text class="t" x="363" y="146">server</text>
<text class="e" x="363" y="168">ACL · CRDT</text>

<path class="a" d="M418 140 H452" marker-end="url(#fig7-arrow)"/>

<rect class="zone" x="454" y="16" width="298" height="248" rx="10"/>
<text class="zt" x="468" y="34">ENCRYPTED SPACES &amp; LOCAL STORE</text>
<rect class="box" x="468" y="46" width="270" height="90" rx="8"/>
<text class="t" x="603" y="67">Space "bao" (E2E synced)</text>
<text class="e" x="603" y="87">general chat · bao/log · bao/brain</text>
<text class="e" x="603" y="104">config · secrets · triggers · runs</text>
<text class="e" x="603" y="121">history chunks &amp; memory items</text>
<rect class="box" x="468" y="148" width="270" height="52" rx="8"/>
<text class="t" x="603" y="169">Overlay spaces (read-only)</text>
<text class="e" x="603" y="187">agent (programs/skills) · connectors</text>
<rect class="sub" x="468" y="210" width="270" height="42" rx="8"/>
<text class="t" x="603" y="228">Device local store</text>
<text class="e" x="603" y="244">full trace bodies (never synced)</text>
</g>
</svg>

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
