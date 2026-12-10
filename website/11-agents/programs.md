---
title: Sandboxed programs
description: Write versioned Python modules for the anyrt wasm cage, resolve modules with use(), deploy repositories, and join read-only overlays.
order: 10
aliases:
  - /programs/writing-a-program.html
  - "/programs/modules-and-overlays.html -> #modules-and-overlays"
---
# Sandboxed programs

A program is a Python module stored as an object in a space and executed inside `anyrt`'s wasmtime CPython cage. Every nondeterministic operation crosses the recorded [effect boundary](effects-and-limits.html), and docstrings, `@span` annotations, and imports are checked at deploy time.

## A first program (`anyrt run`)

A pure program needs no account, server, or model key. Save `programs/hello@v1.py`:

```python
"""Return a greeting for the supplied name."""

__any_tool__ = False


def main(args):
    return {"message": "Hello, " + args.get("name", "world")}
```

```sh
anyrt run hello@v1 --programs ./programs --args '{"name":"Ada"}'
```

`anyrt run` prints `{status, value, error, traceRef, durationMs, fuelUsed}` and writes `traces/run_<id>.jsonl` (`anyrt trace show run_<id>` renders it). Under `anyrt serve`, traces go to the `any` server's local store instead. Each invocation starts a fresh Python kernel; cross-run state belongs in database records.

## Layout and naming

| Form | Path | Use |
|---|---|---|
| flat | `programs/<name>@vN.py` | cron jobs, small tools |
| folder | `programs/<name>@vN/program.py` | larger tools; co-located tests and fixtures are ignored on deploy |

Version suffixes (`@vN`) are explicit — there is no floating `latest`. Published overlay versions are immutable (ship edits as `@vN+1`), whereas programs inside your own working space can be updated in place.

## Module docstrings and `@span` tools

The module docstring is the tool documentation — deploy and agent-authored writes reject missing or oversized docstrings:

- **First line:** self-contained summary, **≤ 80 chars** (cached on the `summary` property).
- **Total cap:** **≤ 12 lines / ≤ 800 chars** (since tool docstrings enter the standing prompt). Extra notes belong in `#` comments.

A program callable as a model tool sets `__any_tool__ = True` and annotates every public function with `@span(kind=...)` (required call form — never bare `@span`):

```python
__any_tool__ = True


@span(kind="getter")  # noqa: F821 - guest global
def jobs(space):
    """Bars for a space → [{job, label, status, current, total, …}].

    status ∈ running | done | failed | cancelled."""
    ...


@span(kind="mutator")
def start(space, job, label, total=0, current=0, detail="", program=""):
    """Begin (or resume) a job's bar → process id."""
    ...
```

- `kind` is `getter`, `mutator`, or `setup` (descriptive only — capability enforcement happens at the host boundary).
- `_`-prefixed helpers and `main(args)` stay hidden from the prompt inventory; `main(args)` is the trigger entry point.
- **Keep module top level pure:** defs and constants only, zero effects at import time (tool modules execute on every prompt build).
- **Preserve upstream field names** in trimmed results (`html_url`, `updated_at`, etc.) rather than inventing new names that contradict model priors.

## Curated builtins and import allowlist

Guest globals (`use`, `effect`, `EffectError`, `span`, `http`, `blob` / `Blob`, `now`, `rand`, `env`, `uuid4`, `instant`, `ts_s`, `fmt_ts`, `tz_offset`, `values`, `effects`, `describe`, `inferSchema`, `subcell`, `print`, `help`) are injected into every cell. Rebinding them at module scope raises `ReservedNameError`.

| Tier | Allowed modules |
|---|---|
| Pure stdlib | `json`, `re`, `string`, `textwrap`, `unicodedata`, `difflib`, `csv`, `html`, `email`, `xml.etree`, `urllib.parse`, `tomllib`, `math`, `decimal`, `fractions`, `statistics`, `calendar`, `itertools`, `functools`, `collections`, `contextlib`, `dataclasses`, `enum`, `typing`, `base64`, `struct`, `zlib`, `gzip`, `zipfile`, `tarfile`, `hashlib`, `hmac`, seeded `uuid`/`random`/`secrets`, `inspect`, `ast` |
| Vendored pure-Python | `bs4` + `soupsieve`, `markdownify` |
| Proxied | `datetime`/`time` (through `time.now`/`sleep`), `os` (`os.environ` via `env.get`), `io` (no file openers), `tempfile` (backed by `Blob`), `sqlite3` (`:memory:` only), `mimetypes` |

Side-door imports (`pathlib`, `socket`, `subprocess`, `threading`, `asyncio`, `urllib.request`, `pickle`, …) and builtins like `open`, `eval`, `exec`, `compile`, `globals`, `locals`, and `vars` are blocked. `help(obj)` delegates to `describe(obj)`.

## Agent-authored programs

The agent can write, patch, update, or delete programs in its working space via `programs@v1` (`create_program` / `edit_program` / `update_program` / `delete_program`). Writes enforce deploy's docstring, syntax, `@span`, and import checks plus a post-save `use()` probe (broken tools keep `any_tool: false` with `{ok: false, saved: true, hint}`). Authored programs cannot shadow specs exported by a joined overlay and carry no extra privileges beyond normal cells.

## Modules and overlays

| | `import x` | `use("x@vN")` |
|---|---|---|
| source | bundled into kernel | an object in a space |
| version | fixed at kernel build | resolved per call, cached by `(objectId, marker)` |
| determinism | by construction | recorded (`module.resolve` effect carrying full source) |
| dependency scope | global | bound to defining space |

Resolution order:
1. **`name@vN`** → working space (never an overlay; local copies intentionally shadow).
2. **`alias:name@vN`** → overlay space configured in `[overlays]` of `anybao.toml`.
3. **`spaceId:name@vN`** → explicit space id.
4. **Transitive:** an unqualified `use()` inside a loaded module resolves in that module's own defining space (cross-repo deps use `alias:name@vN`).

`module.resolve` records the full source text (spilling values > 64 KB to blobs), so traces replay bit-exact even after programs are edited or deleted.

### Repos, `anyrt deploy`, and joining overlays

A repo directory holds `<src>/programs/`, `<src>/skills/`, and `README.md`. Publish it hash-gated to a space (never creates the space) and optionally export a read-only guest invite for other devices/accounts:

```sh
REPO=$(curl -s -X POST http://127.0.0.1:2046/v1/spaces -H 'Content-Type: application/json' -d '{"name":"my-repo"}' | jq -er .id)
anyrt deploy --source repos/_agent --target "$REPO"
TOKEN=$(any invite guest-key "$REPO" | jq -er .inviteToken)
```

In `anybao.toml`, list overlays under `[overlays]` (`agent = { space = "…", invite = "…" }`); on boot `anyrt serve` calls `POST /v1/spaces/join` when an `invite` is present. A running `anyrt serve` never reads program source from disk — it resolves strictly from synced spaces, while `anyrt run` defaults to `--programs` unless `--from-space <space>` is passed.

### Pre-deploy checklist

- Docstring first line ≤ 80 chars; total ≤ 12 lines / 800 chars.
- `main(args)` defined for trigger or CLI invocation.
- `__any_tool__ = True` ⇒ `@span(kind=…)` and docstring on every public function.
- Zero effects at module import time; only allowlisted imports and no kernel-global rebinds.
