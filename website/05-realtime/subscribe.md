---
title: Subscribe
description: The windowed query/subscribe primitive — one POST returns a snapshot and then streams added/updated/removed deltas until the stream closes.
order: 10
---
# Subscribe

A subscription is a live version of a [query](../database/reading-data.html): the same filter, sort and limit, but instead of one response you get a snapshot followed by a stream of windowed deltas over Server-Sent Events. The engine holds the window for you — no client-side diffing, buffering, or version bookkeeping. The client's whole loop is: replace the window with `snapshot.records`; on `changes`, store the full `doc` of each `added` / `updated` record and drop the `removed` ids; render in the query's sort order (a map keyed by id holds membership, not order); on reconnect, replace the window with the new snapshot.

## Endpoints

| Scope | Endpoint | Records |
|---|---|---|
| Cross-object | `POST /v1/spaces/:spaceId/objects/query/subscribe` | one row per object in the space (the `objects` storage collection) |
| Per-object dataset | `POST /v1/spaces/:spaceId/query/subscribe` | rows of one dataset on one object (`chat_messages`, `editor_blocks`, a runtime dataset…) |
| Shared dataset | `POST /v1/spaces/:spaceId/datasets/query/subscribe` | every object's records of one runtime dataset declared `shared` — see [Shared datasets](../database/runtime-datasets.html#shared-datasets) |
| Space list | `POST /v1/spaces/query/subscribe` | the account's spaces — see [Live space list](space-list.html) |
| Files | `POST /v1/spaces/:spaceId/objects/:objectId/files/query/subscribe` | an object's payload rows — see [Downloading](../files/downloading.html) |
| Devices | `POST /v1/devices/query/subscribe` | the account's devices — see [Devices](../auth/devices.html) |

The body is the same one `…/query` takes, plus two stream-only knobs:

```json
{
  "objectId": "obj_abc",
  "dataset": "chat_messages",
  "filter": { "creator": "A5k…" },
  "sort": ["-_ver.id", "-id"],
  "limit": 50,
  "includeTotal": true,
  "mailboxCapacity": 256,
  "driftBudgetPercent": 30
}
```

| Field | Notes |
|---|---|
| `objectId` | per-object variant only |
| `dataset` | per-object and shared-dataset variants |
| `filter`, `sort`, `limit`, `offset` | as in a snapshot query; `limit > 0` without `sort` is `400 request.invalid_field` — a live window has to be ordered |
| `includeTotal` | populates `total` and `hasNext` in the snapshot frame only, counted in the snapshot's own read — no `changes` frame carries a total |
| `projection` | shapes the snapshot and every later `changes` record — see [Reading data](../database/reading-data.html) |
| `mailboxCapacity` | per-subscriber event mailbox; default 256, minimum 16 |
| `driftBudgetPercent` | share of `limit` the window may lose before the stream closes; default 30. A window at `offset: 0` refills from storage and loses rows only while a refill fails; a window past an offset loses every held row that is deleted or stops matching |

`includeDeleted` is not supported on a subscription. The field set is closed: an unknown top-level key answers `400 request.unknown_field`. Errors raised before the stream opens (`space.not_found`, `request.missing_field`, …) come back as the normal JSON error envelope; once the response is `200 text/event-stream`, problems are `closed` frames.

## Frames

```
event: ready
data: {}

event: snapshot
data: {"records":[{"id":"msg_1","text":"hello","_ver":{…}}],"total":17,"hasNext":true}

event: changes
data: [{"versionId":"!!%>",
        "added":  [{"id":"msg_2","doc":{…},"ops":[{"type":"$set","path":[],"payload":{"text":"hi"}}]}],
        "updated":[{"id":"msg_1","doc":{…},"ops":[{"type":"$set","path":["text"],"payload":"hello!"}]}],
        "removed":[{"id":"msg_0","reason":"displaced"}]}]

: keepalive

event: closed
data: {"reason":"overflow"}
```

1. **`ready`** — sent once the subscription is registered. Wait for it before treating the stream as live.
2. **`snapshot`** — sent once, right after `ready`. `records` is the materialized window; `total` / `hasNext` appear only with `includeTotal`. The snapshot and the first event sit at adjacent versions with nothing missed in between, so integrate the snapshot first, then apply changes in order.
3. **`changes`** — a JSON array of one or more events, each `{versionId, added?, updated?, removed?}` (an empty list is omitted). `added` and `updated` carry the full post-apply `doc` plus the `$set` / `$unset` `ops` of the triggering change. Most clients overwrite their local entry with `doc`; clients that want atomic field merges apply `ops` (`path: []` with an object payload is a multi-field set at the record root) and read `modifiedAt` / `modifiedBy` from `doc` when present (`ops` can omit them). `$inc`, `$addToSet` and `$pull` are never emitted — the engine collapses them to the merged `$set` before delivery, so non-Go clients never reimplement CRDT merge rules.
4. **`: keepalive`** — a comment every ~25 s while idle, defeating idle proxy timeouts.
5. **`closed`** — terminal.

`versionId` is the per-change DAG order on *this* peer. It is useful for fencing ("processed up to X") but is not comparable across devices.

A window at `offset: 0` whose sort ends in `id` stays equal to a fresh query of the same body. When a change's own event cannot say everything that happened to the window, the engine re-reads the window from storage and sends what it found — `added`, `updated` and `removed` alike — in an event of its own, right after. That event has an empty `versionId`, and its `added` and `updated` records carry `doc` and no `ops`. Apply every event, and take `doc` whole for any record that carries no `ops`.

### `removed` carries a reason

| Reason | Meaning | What to do |
|---|---|---|
| `deleted` | the record was tombstoned | drop it for good |
| `filtered-out` | an update made it stop matching `filter` | it still exists; drop from this view only |
| `displaced` | a sort-key change or a higher-ranked arrival pushed it past `limit` | it still exists, just outside the window |

Only `deleted` means the record or object is gone. The other reasons remove it from this view only: the same filtered, limited snapshot can still exclude it. A separate query by ID can establish whether it still exists.

An object deletion also arrives as a removal with an empty `versionId`. Apply every such event directly; do not discard it because a version comparison fails. Tombstone rows are not streamed: `includeDeleted` is snapshot-only and refused on `/subscribe` with `400 request.invalid_field`.

## Closing and recovery

| Reason | Cause |
|---|---|
| `server_shutdown` | the server received a signal (or, on a managed server, `POST /v1/shutdown`); in-flight streams emit this frame before the listener goes down; a stream still writing a second later is cut |
| `deauthorized` | the account behind the stream was torn down in place (`DELETE /v1/auth`, or a switch to another account) while the server stays up — re-read `GET /v1/auth` before resubscribing; or the [key](../operations/security-model.html#keys-for-outside-tools) of the stream was revoked or changed |
| `sdk_closed` | the space or the engine was closed |
| `overflow` | events arrived faster than the client drained them and the mailbox (`mailboxCapacity`) filled; the engine closes the stream rather than drop events |
| `drifted` | the engine could not keep the window equal to storage: its losses reached `driftBudgetPercent` of `limit`, a row could not be read, or the window could not be re-read after a rebuild of its rows |
| `object_deleted` | the object behind a per-object stream (one object's dataset, one object's files) was deleted; the view is gone for good and a new POST for it is refused |

Recovery is the same for all of them but `object_deleted`: **open a new POST and take the fresh snapshot**. There is no replay across reconnects and no resume cursor — the new snapshot already reflects current state, which is strictly cheaper than reconstructing it from a backlog. Before every attempt read `GET /v1/auth`: `authorized: false` means clear the view and wait on `GET /v1/auth?wait=<revision>` (a restart, or a managed host between accounts — the example below waits for the original account to come back; a host cancels the watcher on a deliberate sign-out), a different `accountId` means clear the view and stop. Make the same check after a `401 auth.required`, a failed request or a stream that ends without `closed` — an account switch can swallow the terminal frame. A tool with a limited key makes it with `GET /v1/keys/me` ([Realtime](index.html)).

`overflow` and `drifted` are split only so you can log and back off sensibly: a burst of `overflow` on a hot storage collection is the hint to raise `mailboxCapacity` (or to look at how slowly the consumer drains), a stream of `drifted` on a churny list paged past an offset is the hint to raise `driftBudgetPercent` or widen `limit`.

> **Note.** The drift budget needs a window to measure against: with `limit: 0` it is off and the stream holds every match. Only a whole-object read, such as one document's `editor_blocks`, subscribes without a limit.

## Client example: fetch streaming, no EventSource

Windowed subscribes are `POST`, so the browser's `EventSource` cannot open them. Parse the SSE frames from a streaming `fetch` body instead, and wrap the stream in one retry loop: a `closed` frame, a stream that ends without one, and a request that failed for a passing reason all mean "open a new POST and replace the window with its snapshot" — except `closed{object_deleted}`, which ends the view: the object is gone and a new POST for it is refused. Node.js 18+ or an allowlisted desktop renderer (an ordinary web page hits the server's CORS policy); `SPACE` is a space id, `CHAT` the [general chat's root](../types/chat.html#finding-the-chat-object), `ACCOUNT` the `accountId` from `GET /v1/auth`. `windowChanged` is where your renderer goes — sort by `_ver.id`, then `id`, both descending, for this query — and `stop.abort()` is what the view calls on close:

```js
const API = "http://127.0.0.1:2046/v1";
const SPACE = "<spaceId>", CHAT = "<chatId>", ACCOUNT = "<accountId>";
const stop = new AbortController();
let messages = new Map();

function windowChanged() {
  console.log(`${messages.size} messages in the current window`);
  // Render [...messages.values()] sorted by the query's sort keys.
}

async function requireOK(res) {
  if (res.ok) return res;
  const body = await res.json().catch(() => null);
  throw Object.assign(new Error(body?.error?.code ?? `HTTP ${res.status}`),
    { status: res.status, code: body?.error?.code });
}

async function expectedAccount(signal) {
  let auth = await (await requireOK(await fetch(`${API}/auth`, { signal }))).json();
  if (!auth.authorized) { messages.clear(); windowChanged(); }
  while (!auth.authorized) {
    // Answers once the auth state changes, or after 25 s with the same state.
    const wait = `${API}/auth?wait=${encodeURIComponent(auth.revision)}`;
    auth = await (await requireOK(await fetch(wait, { signal }))).json();
  }
  return auth.accountId === ACCOUNT;
}

function pause(ms, signal) {
  return new Promise((resolve, reject) => {
    signal.throwIfAborted();
    const aborted = () => { clearTimeout(timer); reject(signal.reason); };
    const timer = setTimeout(() => {
      signal.removeEventListener("abort", aborted);
      resolve();
    }, ms);
    signal.addEventListener("abort", aborted, { once: true });
  });
}

// Returns after `closed` or clean EOF. Both return to the same retry loop.
async function subscribe(url, body, onFrame, signal) {
  const res = await requireOK(await fetch(url, {
    method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body), signal,
  }));
  if (!res.body) throw new Error("Subscription response has no body");
  const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
  let buf = "";
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) return;
      buf += value;
      let boundary;
      while ((boundary = /\r?\n\r?\n/.exec(buf))) {
        const frame = buf.slice(0, boundary.index);
        buf = buf.slice(boundary.index + boundary[0].length);
        let event = "message";
        const data = [];
        for (const line of frame.split(/\r?\n/)) {
          if (line.startsWith("event:")) event = line.slice(6).trim();
          if (line.startsWith("data:")) data.push(line.slice(5).replace(/^ /, ""));
          // Keepalive comments and fields this client does not use are ignored.
        }
        if (!data.length) continue;
        const payload = JSON.parse(data.join("\n"));
        onFrame(event, payload);
        if (event === "closed") return;
      }
    }
  } finally {
    await reader.cancel().catch(() => {});
    reader.releaseLock();
  }
}

function onFrame(event, data) {
  if (event === "closed" && data.reason === "object_deleted") {
    messages.clear();
    stop.abort();                          // the object is gone: nothing to reopen
  } else if (event === "closed" && data.reason === "deauthorized") {
    messages.clear();
  } else if (event === "snapshot") {
    messages = new Map((data.records ?? []).map(r => [r.id, r]));
  } else if (event === "changes") {
    for (const ev of data) {
      for (const r of ev.added ?? []) messages.set(r.id, r.doc);
      for (const r of ev.updated ?? []) messages.set(r.id, r.doc);
      for (const r of ev.removed ?? []) messages.delete(r.id);
    }
  } else return;
  windowChanged();
}

async function run(signal) {
  while (!signal.aborted) {
    try {
      if (!await expectedAccount(signal)) {
        messages.clear();
        windowChanged();
        return;                            // another account is authorized
      }
      await subscribe(`${API}/spaces/${SPACE}/query/subscribe`,
        { objectId: CHAT, dataset: "chat_messages", sort: ["-_ver.id", "-id"], limit: 50 },
        onFrame, signal);
    } catch (e) {
      if (signal.aborted) return;
      if (e.status === 401) { messages.clear(); windowChanged(); }
      // Retry transport/server failures, 429 and 401 auth.required; other client errors need a fix.
      if (e instanceof SyntaxError || e.code === "token.invalid" ||
          (e.status >= 400 && e.status < 500 && ![401, 429].includes(e.status))) throw e;
      console.warn("Subscription interrupted:", e.message);
    }
    await pause(1000, signal);
  }
}

run(stop.signal).catch(e => { if (!stop.signal.aborted) console.error(e); });
// When the view closes: stop.abort();
```

From the shell, `curl -N` shows the raw frames, and the CLI prints one JSON object per frame (`{"event": …, "data": …}`) so the stream pipes through `jq`. `--properties` opens the cross-object stream; an object id plus `--dataset` opens a per-object one; `--all-objects` plus `--dataset` opens a shared dataset's:

```bash
curl -N http://127.0.0.1:2046/v1/spaces/SPACE/objects/query/subscribe \
  -H 'Content-Type: application/json' \
  -d '{"filter":{"any.type":"page"},"sort":["-modifiedAt","-id"],"limit":20}'

any query-subscribe SPACE --properties --filter '{"any.type":"page"}' --sort -modifiedAt,-id --limit 20
any query-subscribe SPACE CHAT --dataset chat_messages --sort -_ver.id,-id --limit 50 --total \
  | jq 'select(.event=="changes") | .data[]'
any query-subscribe SPACE --all-objects --dataset TYPE_hours --sort -start,-_objectId,-id --limit 48
```

## What to subscribe to

- **`objects`** (cross-object) — one row per object holding computed property values. Creates land as `added`, property writes as `updated`, deletes as `removed` with `reason: "deleted"` — the canonical place to observe deletion across a space.
- **`editor_blocks`** — the block tree of one document; every frame ships the full post-apply block, whether it came from a block write or a bulk markdown import. See [Editor](../types/editor.html).
- **`chat_messages`** — one message per `added`; a reaction toggle arrives as an `updated` event with a `$set` / `$unset` op under `reactions.<emoji>.<accountId>`. See [Chat](../types/chat.html).
- **A shared dataset** (`…/datasets/query/subscribe`) — the changes of every object's records, ids `<objectId>/<recordId>`. Deleting an object arrives as `removed` entries for the records it held, in batches with an empty `versionId`. `_ver` orders one object's changes only, so sort on a declared field, then `id`, and bound the stream with a `limit`: an unbounded one holds every record of the dataset. See [Shared datasets](../database/runtime-datasets.html#shared-datasets).

Records ship their full stored form — `_ver` included (and `_traces` / `_deletedAt` when present) — unless you send a `projection`, which shapes the snapshot and every later `changes` record alike, so the stream cannot widen on you. Hold one subscription per open view and size the window for the UI — the engine holds the window on the server side as well, so `limit` is memory on both ends.
