---
title: Effects, traces & limits
description: The recorded host syscall boundary, read-vs-mutate classification, strict and loose trace replay, fuel budgets, and cooperative checkpoints.
order: 20
aliases:
  - /programs/effects.html
  - "/programs/traces-and-replay.html -> #traces-and-replay"
  - "/programs/limits.html -> #limits-and-budgets"
---
# Effects, traces & limits

Guest Python inside `anyrt` has no sockets, filesystem, or independent clock. Every external interaction crosses a single host boundary as a named **effect**, flows through one pipeline, and writes an append-only trace record.

## The syscall boundary

See the [Effects catalog](../reference/effects-catalog.html) for every syscall signature and capability token. Core groups include:

- **HTTP & blobs (`http.get/post/put/patch/delete/head`, `http.get_many`, `blob.*`):** Outbound requests mirroring `requests` idioms (`params`, `headers`, `json`, `credential`, `redirects`). Binary bodies return `.blob` (`Blob` handle) rather than `.text`. `http.get_many` uses a `batch` effect to execute concurrently on the host while recording results deterministically in input order.
- **State, config & wiring (`config.get/set`, `runtime.get`, `mailbox.drain`, `bao.status`):** Agent config (secret namespaces refused) and runtime wiring (`any.base_url`, `overlays.aliases`, `bao.space`, `shell`).
- **Determinism pins (`time.now`, `uuid4`, `sleep`, `env.get`, `fuel.state`):** `time.now` backs `datetime.now()` and `time.time()`; `random`, `secrets`, and `uuid` seed from the trace header rather than recording each draw; `sleep` caps at 300 s.
- **Code & consent (`module.resolve`, `oauth.connect/status/disconnect`):** `use()` module loading and zero-token PKCE OAuth flows.
- **Introspection & optional shell (`trace.*`, `effects.*`, `span.begin/end`, `sh.*`, `fs.*`):** Query past runs/effects from guest code (`effects.of`, `effects.get`, `effects.runs`, `effects.query`), and shell/file syscalls when built with the `shell` feature.

Every crossing executes the same host pipeline: `normalize (sorted JSON → sha256 key) → capability check → replay/mock consult → execute → record → return`. Failures record in the trace and raise `EffectError` into the guest.

### Read vs. mutate classification

The host computes `meta.class` (`read` or `mutate`) and the required capability strictly from `(method, url)` against the `any` server base URL — guest `@span(kind=...)` labels are advisory only:

| Route | Class | Capability |
|---|---|---|
| `GET` / `HEAD` | read | `data.read` (Any server) or `net.http` (external) |
| Any server `POST …/query`, `…/objects/query`, `…/search`, `…/aggregate` | read | `data.read` |
| Any other Any server request | mutate | `data.write` |
| LLM completion endpoints (`/v1/messages`, `/chat/completions`, `/v1/complete`) | read | `llm.chat` |
| All other requests | mutate | `net.http` |

> **Why it matters.** Because redaction, capability checks, and `read`/`mutate` classification happen on the host side of one serialized crossing, guest code and model cells carry zero ambient authority.

## Traces and replay

Under `anyrt serve`, trace bodies write to device-local `/v1/local` collections (`trace_records`, `trace_blobs`, `trace_runs`) — retained 60 days for conversations (`retain_conversations`) and 30 days for jobs (`retain_jobs`) unless set to `"never"`. Under `anyrt run` (or `[traces] backend = "file"`), traces write to `traces/run_<id>.jsonl` with a `.blobs` sidecar (`> 64 KB` values spill to `{"__blob": "sha256:…", "bytes": N}`).

Only lean **`agent_runs` summaries** sync across devices (`runId`, `program`, `device`, `startedAt`, `endedAt`, `durationMs`, `status`, `errorType`, `turns`, `cells`, `effects`, `mutations`, `tokens`, `costUsd`, `model`, `title`, `triggerId`). Deep trace inspection runs on the device that executed the run:

```sh
anyrt trace ls --addr http://127.0.0.1:2046 --program toolcaller
anyrt trace show --addr http://127.0.0.1:2046 run_<id> --stats --seq 42
anyrt trace follow --addr http://127.0.0.1:2046
anyrt trace stats --addr http://127.0.0.1:2046
```

Each JSONL trace holds `header` (`startedAt`, `seed`), `effect` (`seq`, `key`, `meta.class`, optional `span` / `meta.hosted`), `span` (`begin`/`end` view collapse), and terminal `cell` records (`ok`, `interrupted`, `fuel_used`, `duration_ms`).

| Mode | Matching | Use |
|---|---|---|
| **strict (`replay`)** | Cursor over effect sequence (`effect` + `key`); cell/span checkpoints verified | Golden tests & bit-exact determinism |
| **loose (`mock`)** | Lookup by `(effect, key)` FIFO; misses fail or execute live (`mocked: false`) | Debugging edited code against old traces |

Replay needs no secrets: credential headers are resolved after recording canonical inputs, and `module.resolve` records carry full source text.

## Limits and budgets

| Limit | Mechanism & default | Effect |
|---|---|---|
| **Instruction budget (fuel)** | `wasmtime` counter: **50B instructions/run** | Traps deterministically as `FuelExhausted`; terminal cell records `ok: false` |
| **Wall timeout (epoch)** | Checked at function/loop boundaries every **10 ms**: **120 s** (`anyrt run`) / **3600 s** (`anyrt serve`) | Cooperative in host calls (HTTP timeouts, shell process kill) |
| **Hard break** | Interrupt flag checked on every epoch tick | Ends run with `interrupted: true` (`POST /break/:runId`) |
| **Blob spill** | `64 KB` per recorded value | Automatically externalized into `trace_blobs` / `.blobs` |

Python inside the cage is single-threaded and synchronous (no `threads`, no `async`), and guest memory lasts for a single run (`MemoryError` on OOM). Note `oauth.connect` blocks up to 120 s and must not run from cron triggers.

For long batch backfills, poll `effect("fuel.state", {})` (`{remaining, budget}`) cooperatively and save a cursor record before exhaustion:

```python
JOB = "my-sync"

def main(args):
    c = use("agent:any@v1")
    space, brain = c.bao_space(), c.get_brain()["objectId"]
    rows = c.query(space, brain, "agent_job_state", filter={"id": JOB}, limit=1)
    cursor = rows[0].get("cursor", 0) if rows else 0
    for page in pages_from(cursor):
        process(page)
        cursor = page["next"]
        f = effect("fuel.state", {})
        if f["remaining"] < f["budget"] * 0.15:
            c.upsert_record(space, brain, "agent_job_state", JOB, {"cursor": cursor})
            return {"ok": True, "resumed_at": cursor, "partial": True}
    c.upsert_record(space, brain, "agent_job_state", JOB, {"cursor": cursor})
    return {"ok": True, "partial": False}
```
