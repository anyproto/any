---
title: Embedding & testing anyrt
description: Embed anyrt as a Rust library or run anyrt serve, enforce one-agent-per-chat across devices, and test programs under the real kernel harness.
order: 80
aliases:
  - /agents/embedding-anyrt.html
  - "/programs/testing.html -> #testing-programs-and-the-harness"
  - "/testing/anybao-harness.html -> #testing-programs-and-the-harness"
---
# Embedding & testing anyrt

`anyrt` is a Rust crate with a thin CLI on top. Apps embed it as a library inside the host process; headless setups run `anyrt serve` beside an `any` server. Both require building the wasm kernel first and follow the same single-responder election and replay-deterministic test harness.

## Build order

From the `anybao` repository (`make build` in `any` does not build `anyrt`):

```sh
nix develop        # canonical env (or: direnv allow)
uv sync
make kernel        # componentized CPython → bin/kernel.wasm
make runtime       # runtime/target/release/anyrt
make runtime-shell # binary with shell effects enabled (bash tool)
```

Build the kernel before compiling any Rust consumer — `kernel.wasm` embeds straight into the binary or library, while programs and skills load from spaces at runtime.

## Embedded Rust library vs. `anyrt serve`

In embedded mode (used by the desktop app), start the runtime in-process with `tracing` initialized:

```rust
let mut cfg = anyrt::Config::builder()
    .addr("http://127.0.0.1:2046")
    .agent_space("bao")
    .overlay_with_invite("agent", "<repoSpaceId>", "<inviteToken>")
    .build();
anyrt::config::bootstrap(&mut cfg);
let agent = anyrt::serve::start(cfg)?;
// … agent.stop() on shutdown
```

Public modules include `Config` / `ConfigBuilder` (including `consent_hook`, `secret`, `secret_override`), `serve::{start, AgentHandle, RunCtx}` (`AgentHandle::set_secret`), `runner::{Cage, RunOutcome, run_program}`, `replay`, `deploy`, and `anyapi::Client`.

In standalone mode (`anyrt serve`), configure `anybao.toml` (`addr`, `[agent] space`, `[overlays]`, `[paths] traces`) and run beside `any run` and your UI ([anyrt CLI](../reference/anyrt-cli.html), [anybao.toml](../reference/anybao-toml.html), [Security model](../operations/security-model.html)).

## One agent per chat across devices

Never run two runtimes (`anyrt serve` and an embedded desktop app) simultaneously against the same machine/working space without letting the [Devices](../auth/devices.html) election arbitrate. Across devices, each runtime registers under `apps.bao` and polls `GET /v1/devices` every 10 s:

- **Active winner:** claims `chat-watch` and unassigned triggers, and runs standing maintenance jobs.
- **Standby:** stops `chat-watch` (no double replies) while continuing to fire triggers explicitly pinned to its own `peerId` and answering `POST /run`.
- **Takeover:** reconnect snapshot delivers missed chat messages so offline turns are not lost.

> **Why it matters.** Election arbitration prevents a sleeping laptop waking up and double-answering messages already handled by another device.

## Testing programs and the harness

Because every nondeterministic action crosses a recorded effect boundary, tests run offline and replay deterministically across six layers:

| Layer | Coverage | Runner |
|---|---|---|
| **L0** runtime unit | Rust broker, capabilities, trace/replay, deploy, resolver, triggers, routes | `cargo test --manifest-path runtime/Cargo.toml` |
| **L2** guest kernel fidelity | Programs executed host-side under the real kernel (`tests/kernelenv.py`) with fake effects | `uv run pytest` |
| **L3** binary e2e | `anyrt run` subprocess against stdlib fake `any` + LLM servers | `uv run pytest` (when kernel + binary exist) |
| **L4** wire integration | Against a live `any` server (`-m integration`) | `ANYBAO_TEST_SERVER=… make test-integration` |
| **L5 / L6** evals & gate walk | Live retrieval recall evals and human cutover checklist | opt-in / manual |

`tests/kernelenv.py` stubs the host effect call inside the real guest kernel — so disallowed imports (like `import subprocess`) fail identically to wasm production, `use("name@vN")` resolves real files, and unknown effects fail loudly:

```python
from kernelenv import load_kernel

def test_remind_posts_to_chat():
    sent = []
    class FakeAny:
        def chat_send(self, space, chat_id, body):
            sent.append((space, chat_id, body))
            return {"versionId": "v1", "changeId": "c1", "recordIds": ["m1"]}

    app = load_kernel(any_client=FakeAny())
    app.use("remind@v1").main({"space": "bao", "chatId": "chat1", "text": "stand up"})
    assert sent[0][2]["text"] == "⏰ Reminder: stand up"
```

`load_kernel(effect=…, any_client=…, llm_chat=…, programs_dir=…, module_source=…, shell=…)` also lets connectors fake HTTP calls cleanly. For LLM providers, keep one recorded JSON response fixture per wire format (`tests/fixtures/llm_*.json`, JSONL fixtures one record per line); replay tests run `toolcaller@v1` against recorded traces with zero API calls (`make test`, `make lint`).

### One-shot tests and the persistent scratch rig

- **Local or deployed smoke tests:** `anyrt run webSearch@v1 --from-space bao --args '{"query":"local-first sync"}'` or `POST http://127.0.0.1:7010/run` (with `{program, args}` or inline `{source}`). Pass `--secrets-file ./.connectors.env` for transient secrets in `anyrt run`.
- **Scratch rig:** Keep a separate `any` server (`--data-dir … --addr 127.0.0.1:7009 --config …`), separate serve `control_port`, and separate overlay/working spaces in a gitignored `anybao.test.toml` (`anyrt deploy --source . --target agent --config-file anybao.test.toml`). Traces isolate to the scratch server's `/v1/local`, and resetting state is just `any --addr 127.0.0.1:7009 space delete --yes <id>`.
