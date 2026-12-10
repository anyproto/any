---
title: Starter apps & JS helper
description: Copy-pasteable zero-dependency JavaScript helper (any.mjs) plus two runnable starter apps — a live collaborative notes web app and an external chat bot.
order: 55
---
# Starter apps & JS helper

Any exposes plain HTTP/JSON and Server-Sent Events on `127.0.0.1:2046/v1` — there is no proprietary SDK lock-in or build step required. To make building applications effortless right away, drop the single-file `any.mjs` helper into a browser page or Node.js script and start from one of the runnable starter apps below.

## The JS helper (`any.mjs`)

<a href="../assets/examples/any.mjs" download>Download `any.mjs`</a> — ~240 lines, zero dependencies, runs in Node.js 18+ and browsers (`curl -fsSLO https://docs.any.org/assets/examples/any.mjs`).

```js
import { AnyClient } from "./any.mjs";

const any = new AnyClient("http://127.0.0.1:2046/v1");
const space = await any.createSpace("Notes");
const { objectId } = await any.createObject(space.id, {
  type: "page",
  initialProperties: { any: { name: "Hello Any" } },
});

await any.putMarkdown(space.id, objectId, "# Hello Any\n\nLive-synced locally first.");

const stop = new AbortController();
any.subscribeObjects(
  space.id,
  { filter: { "any.type": "page" }, sort: ["-modifiedAt", "-id"], limit: 20 },
  { onWindow: rows => console.log("Live pages:", rows.map(r => r.any?.name)) },
  { signal: stop.signal },
);
```

### Included methods

| Area | Methods on `AnyClient` |
|---|---|
| **Auth & spaces** | `auth()`, `health()`, `listSpaces()`, `createSpace(name, extra)` |
| **Objects & props** | `createObject(spaceId, body)`, `setProperties(spaceId, objectId, ownerId, patch)` |
| **Queries & writes** | `queryObjects(spaceId, body)`, `query(spaceId, objectId, dataset, body)`, `modify(...)`, `deleteRecords(...)` |
| **Live streams** | `subscribeObjects(...)`, `subscribeDataset(...)`, `subscribe(path, body, handlers, opts)` |
| **Markdown** | `getMarkdown(...)`, `putMarkdown(spaceId, objectId, content, { ifVersion })`, `patchMarkdown(...)`, `appendMarkdown(...)` |
| **Chat & search** | `ensureGeneralChat(spaceId)`, `sendChat(spaceId, chatId, body)`, `search(spaceId, query, opts)` |
| **Files & processes** | `uploadFile(...)`, `fileContentUrl(...)`, `deleteFile(...)`, `startProcess(...)`, `updateProcess(...)`, `finishProcess(...)` |

Every `subscribe*` helper handles the full Any contract automatically: pre-flight `/auth` checks, `ready` → `snapshot` → `changes` window maintenance, `deauthorized` window clearing + `?wait=<revision>` recovery, and clean stop on `object_deleted` or account switches. Errors surface as `AnyError` with `status`, `code`, and `details`.

## Starter 1: Live Collaborative Notes Web App

A complete single-file web app (<a href="../assets/examples/notes-app.html" download>download `notes-app.html`</a> alongside <a href="../assets/examples/any.mjs" download>download `any.mjs`</a>) with space switching, note creation, real-time object subscriptions, full-text + vector search, and optimistic `ifVersion` conflict handling.

With `any run` running in terminal 1, download and serve both files on port `5173`:

```sh
mkdir -p any-notes && cd any-notes
curl -fsSLO https://docs.any.org/assets/examples/any.mjs \
     -O https://docs.any.org/assets/examples/notes-app.html
python3 -m http.server 5173
```

Open **`http://localhost:5173/notes-app.html`** in two browser tabs side by side: creating, renaming, or editing a note in one tab updates the other tab in place over SSE.

> **Why port `5173`?** The `any` server's loopback CORS allowlist permits `http://localhost:5173` and `http://127.0.0.1:5173` (plus desktop-shell origins) so browser pages on other ports cannot hit localhost without a proxy ([Security model](../operations/security-model.html#cors-a-fixed-allowlist-not-a-hole)).

## Starter 2: Live Chat & Search Bot

A minimal Node.js 18+ external agent (<a href="../assets/examples/chat-bot.mjs" download>download `chat-bot.mjs`</a> alongside <a href="../assets/examples/any.mjs" download>download `any.mjs`</a>) that installs a space's `general-chat` bundle, watches `chat_messages` live, posts interim typing states (`agent.done: false`), reports progress via `/v1/processes`, and answers `/search <query>` commands.

```sh
mkdir -p any-bot && cd any-bot
curl -fsSLO https://docs.any.org/assets/examples/any.mjs \
     -O https://docs.any.org/assets/examples/chat-bot.mjs
node chat-bot.mjs
# Prints the created SPACE_ID, CHAT_ID, and an `any chat send` command to test in terminal 2
```

From here, explore [Reading data](../database/reading-data.html), [Subscribe](../realtime/subscribe.html), and [External agents](../agents/external-agents.html).
