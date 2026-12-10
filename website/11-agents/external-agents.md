---
title: External agents
description: How external AI agents and scripts inspect schemas, read and patch markdown, search, stream progress, and converse cleanly over the Any HTTP API and CLI.
order: 5
---
# External agents

An external agent — a desktop copilot, IDE extension, or background script — talks straight to the `any` server's loopback HTTP API (`http://127.0.0.1:2046/v1`) or the `any` CLI without needing `anyrt`. Because writes are CRDT changes applied locally, follow these contracts to avoid overwriting concurrent user edits or polling stale state.

## Discovery and conventions

- **OpenAPI schema:** `GET /v1/openapi.json` returns the server's complete OpenAPI 3.1 spec (useful for generating typed clients or verifying request schemas at runtime).
- **Liveness and identity:** `GET /v1/health` (`any status`) works even before auth, reporting `account`, `networkId`, and `bootstrapping`. Read spaces via `GET /v1/spaces` (`any space list`).
- **Write receipts, not echoed bodies:** Every dataset or module write returns `{versionId, changeId, recordIds}`. Read current state back via `/query` or hold a `/query/subscribe` SSE stream ([Reading data](../database/reading-data.html)).

## Surgical document reads and edits

Avoid `GET → string-replace → PUT` — replacing the whole document discards concurrent block edits from other devices. Instead use the editor [Markdown bridge](../modules/markdown.html):

1. **Export:** `GET /v1/spaces/:spaceId/objects/:objectId/editor/editor_blocks/markdown` returns `{"content": "…", "version": "…"}`.
2. **Patch by quote (preferred):** `PATCH …/editor/editor_blocks/markdown` (`any editor edit`) applies server-side `oldText → newText` replacements against the latest document state:

```sh
curl -X PATCH "http://127.0.0.1:2046/v1/spaces/$SPACE/objects/$OBJ/editor/editor_blocks/markdown" \
  -H 'Content-Type: application/json' \
  -d '{"edits":[{"oldText":"- [ ] Draft release notes","newText":"- [x] Draft release notes"}]}'

any editor edit "$SPACE" "$OBJ" --old '- [ ] Draft release notes' --new '- [x] Draft release notes'
```

   Matches are atomic and all-or-nothing; `markdown.no_match` or `markdown.ambiguous_match` signals that you should re-`GET` rather than overwrite.
3. **Full replacement (`PUT`) with `ifVersion`:** When rewriting most of a page, send the `version` from your `GET` as `ifVersion`. If another change landed in between, the server refuses with `409 markdown.conflict` carrying the current `content` and `version`.
4. **Append-only logs:** `POST …/editor/editor_blocks/markdown/append` adds blocks at the tail in O(appended size) without reading the existing body.

> **Why it matters.** Quoting `oldText` on `PATCH` or sending `ifVersion` on `PUT` guarantees an agent never silently clobbers edits a user made on another device while the agent was thinking.

## Searching and traversing links

Use `POST /v1/spaces/:spaceId/search` (`any search`) to find relevant notes, chat threads, or records:

- Set `"mode": "hybrid"` (default) for natural-language prompts, or `"fts"` for exact error strings, identifiers, or `props` lookups.
- Inspect **`vectorStatus`** (`used`, `unavailable`, `disabled`, `skipped`) and **`truncated`** (`true` means a host-object `filter` hit its read budget before filling the page) before treating results as complete ([Hybrid ranking](../search/hybrid.html)).
- Hydrate hits by `objectId` via `POST /v1/spaces/:spaceId/objects/query` or `…/query`, and traverse explicit `any://` references and backlinks ([Links](../modules/links.html)) rather than scanning entire spaces.

## Participating in chat

Agent replies in a [Chat](../modules/chat.html) carry create-only `agent` metadata so clients show typing indicators, group interim thoughts, and avoid infinite reply loops:

```sh
curl -X POST "http://127.0.0.1:2046/v1/spaces/$SPACE/objects/$CHAT/chat/messages" \
  -H 'Content-Type: application/json' \
  -d '{"text":"Checking recent invoices…","agent":{"name":"billing-bot","done":false}}'

any chat send "$SPACE" "$CHAT" --text "Found 3 unpaid invoices." --agent-name billing-bot --agent-done=true
```

- Set `"done": false` on interim progress updates and `"done": true` on the final message (optionally with `"debugLink": "any://…"` or `"outcome": "error" | "interrupted"`).
- When watching a chat over `POST /v1/spaces/:spaceId/query/subscribe` on `dataset: "chat_messages"`, subscribe sorted `["-_ver.id", "-id"]` with a `limit` and ignore messages carrying your own `agent.name` (or wait for `agent` absent).

## Progress bars and cancellation

Report long-running external work through the [Process registry](../realtime/processes.html) so every connected UI sees live progress and users can cancel from another device:

```sh
curl -X POST http://127.0.0.1:2046/v1/processes -H 'Content-Type: application/json' \
  -d '{"id":"sync-1","kind":"agent","title":"Indexing archive","scope":"account"}'
curl -X POST http://127.0.0.1:2046/v1/processes/sync-1/progress -H 'Content-Type: application/json' \
  -d '{"done":40,"total":100,"message":"batch 2"}'
curl -X POST http://127.0.0.1:2046/v1/processes/sync-1/finish -H 'Content-Type: application/json' \
  -d '{"status":"done"}'
```

- Send `/progress` at least every **15 s** (45 s silence expires the row); stop heartbeating before `/finish`.
- Subscribe to `GET /v1/events/subscribe?type=process.cancel&target=sync-1` to honour cancel requests from the UI (`POST /v1/processes/sync-1/finish {"status":"cancelled"}`).

## Storing agent state

- **Synced across devices:** Declare a hidden type or collection inside a versioned [Bundle](../collaboration/bundles.html) with [Runtime datasets](../database/runtime-datasets.html), derive child objects cleanly with `POST …/bundles/:id/children`, and read/write records via `…/query` and `…/upsert` or `…/modify`. Use `techSpaceId` (from `GET /v1/account`) for account-private config bundles.
- **Device-local only:** Use `/v1/local` storage collections (`GET`/`POST` under `/v1/local`) for caches or large debug logs that should stay on the current machine ([HTTP API — Local store](../reference/http-api.html#local-store)).
