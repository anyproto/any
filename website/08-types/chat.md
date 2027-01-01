---
title: Chat
description: The messenger module — sending, editing, reacting, mentions, and account-private read tracking on the chat_messages collection.
order: 10
---
# Chat

The `chat` module turns an object into a conversation: one `chat_messages` storage collection, one record per message, edits and reactions that merge on every peer, and read state the SDK maintains for you. Any type may declare a part `{"module": "chat"}` ([modules](index.html)) — alone, or next to an editor part — and each of its objects is a conversation; the built-in `page` and the catalog's `task` and `bookmark` declare one next to their body, the object's discussion; the general chat's root declares its own type and hosts its own messages. Chat has one dataset, so one conversation per object. You write through a handful of chat endpoints and read everything — including live updates and unread flags — through the ordinary query primitive.

> **Note.** The general chat is the space's well-known conversation, a derived root every device and member computes (`system:general-chat/v1`). Any other chat is an ordinary object of a type with a chat part, created with `POST …/objects` like any object. A copy (`from`) of a chat-bearing object starts with an empty transcript.

## The model in four sentences

Messages are records on the chat object's `chat_messages` dataset, ordered by `_ver.id` (set at creation, never changed by edits). Writes go through the chat endpoints; all reads and liveness go through `/query` and `/query/subscribe`. Read state is tracked by the SDK, **private to the account** (synced across your devices, never visible to other members — no read receipts, by design) and **forward-only**: a message once read never becomes unread again. Everything a client renders is materialized into ordinary queryable fields — you never compute read state yourself.

## Finding the chat object

The space's general chat is installed by the server's [catalog](../collaboration/bundles.html#the-general-chat):

```bash
curl -X POST http://127.0.0.1:2046/v1/catalog/general-chat/setup \
  -H 'Content-Type: application/json' \
  -d '{"spaceId": "'$SP'"}'
# → 200 { "usecase": "general-chat", "bundles": [ { "id": "system:general-chat/v1",
#          "bundle": { "rootId": "<chat object>", "derived": true, … },
#          "installed": true|false, "typeId": "<chat object>" } ] }
```

The install is a derived, hidden root that is its own type with a chat part, so it accepts messages from the first write, and is filed under the `miniapp` collection, so the chat is a sidebar entry like any other app. Use its `rootId` as `<objectId>` in every endpoint below. The call is adopt-or-install, and a derived root's id is a pure function of the space and the bundle id — every client, on any device, for any member, online or not, computes the same `rootId`, two sides of a 1-1 included. Any other chat is `POST …/objects` with a type that declares a chat part. Chat content cannot be merged across objects (`creator` and `createdAt` are stamped from the change envelope, so copying messages re-attributes and re-times them), which is why the general chat is derived and permanent, and why a copy (`from`) of any chat-bearing object starts with an empty transcript.

## Endpoints

| Method | Path | Purpose |
|--------|------|---------|
| POST | `/v1/spaces/:spaceId/objects/:objectId/chat/messages` | send a message |
| PATCH | `…/chat/messages/:msgId` | edit own message text and attachments |
| DELETE | `…/chat/messages/:msgId` | delete own message |
| POST | `…/chat/messages/:msgId/reactions/:emoji` | toggle own reaction |
| POST | `…/chat/read-all` | mark everything read |
| POST | `…/chat/messages/:msgId/read` | mark the message and everything above it read |
| POST | `…/chat/messages/:msgId/reactions-read` | mark the message's reactions read |

Every write returns the shared write result `{versionId, changeId, recordIds}` — never the message body.

## Message wire shape

This is what `/query` and `/query/subscribe` return for a `chat_messages` record:

```json
{
  "id":               "<change-derived id>",
  "creator":          "<accountId>",
  "createdAt":        {"$date": "2026-05-01T21:00:00.000Z"},
  "modifiedAt":       {"$date": "2026-05-01T21:00:00.000Z"},
  "replyToMessageId": "<msgId>",
  "text":             "**hi** _there_",
  "mentions":         ["<identity1>"],
  "attachments":      { "a1": { "type": "image", "link": "any://f/<spaceId>/<fileId>" } },
  "reactions":        { "👍": { "<identity1>": {"$date": "2026-05-01T21:00:05.000Z"} } },
  "agent":            { "name": "bao", "debugLink": "any://<spaceId>/<debugObjId>#turn_3", "done": true },
  "context":          { "spaceId": "<spaceId>", "objectId": "<objectId>", "view": "object" },
  "unread":           true
}
```

| Field | Who writes it | Notes |
|-------|---------------|-------|
| `creator`, `createdAt`, `modifiedAt` | server-derived | Instants (`{"$date": …}`) from the change's second-resolution clock — display only. Mark a message edited when `_ver.text` differs from `_ver.id`, not by comparing the stamps. Client attempts to set them are rejected. |
| `text` | client | Markdown, ≤ 32 KiB. Rendering is the client's job. |
| `replyToMessageId` | client, create-only | Soft reference (≤ 256 bytes); the target is not validated. |
| `mentions` | server-derived | Identities mentioned in `text` plus the replied-to author. Never accepted from a client. Absent when nobody is mentioned. |
| `attachments` | client, author-editable | Map of short ids (`[A-Za-z0-9_-]{1,64}`) → `{type, link}`. `type` is open (`link`, `image` known — render unknown types as a plain link); `link` ≤ 2 KiB; ≤ 32 entries. |
| `reactions` | server-derived leaves | `emoji → {accountId → instant}`; same shape on read and write. |
| `agent` | client, create-only | Marks an agent-authored message (UI hint, not signature-verified). `name` required (≤ 1 KiB), `debugLink` optional (≤ 2 KiB), `done` required boolean — `false` while the run is still going, so clients show a typing indicator until a `done: true` message lands; `outcome` optional (≤ 64 B, e.g. `interrupted`, `error`) says how a finished run ended when it did not end normally; `react` optional boolean — `true` asks the agent serving the chat to start a run on the message. |
| `context` | client, create-only | The sender's view at send time: `spaceId` required, `objectId` and `view` (an open string such as `object`) optional. How an agent reading the chat resolves "this page". |
| `control` | client, create-only | A signal to the agent serving the chat: `kind` required (open string ≤ 64 B; `break` asks the run in flight to stop), `hard` optional boolean. Rendered as a marker, never as a bubble. |
| `unread`, `unreadMention`, `unreadReactions` | SDK, local scope | Present (`true`) only while set; never synced to other members. |

`text` is required unless `attachments` is non-empty or `control` is set — an attachment-only send is valid. A message with none of them is rejected with `400 chat.text_required`. Other send rejections: `chat.text_too_long`, `chat.reply_id_invalid`, `chat.agent_invalid`, `chat.attachments_invalid`, `chat.context_invalid`, `chat.control_invalid` (all `400`).

## Sending, editing, deleting, reacting

```bash
# send
curl -X POST http://127.0.0.1:2046/v1/spaces/$SP/objects/$CHAT/chat/messages \
  -H 'Content-Type: application/json' \
  -d '{"text": "hello", "replyToMessageId": "abc"}'
# → 201 { "versionId": "…", "changeId": "…", "recordIds": ["<msgId>"] }

# edit (own only)
curl -X PATCH http://127.0.0.1:2046/v1/spaces/$SP/objects/$CHAT/chat/messages/$MSG \
  -H 'Content-Type: application/json' -d '{"text": "hello, world"}'

# replace the attachments too; text is still the full new text
# ({} removes every attachment; leaving the key out keeps them)
curl -X PATCH http://127.0.0.1:2046/v1/spaces/$SP/objects/$CHAT/chat/messages/$MSG \
  -H 'Content-Type: application/json' \
  -d '{"text": "hello, world", "attachments": {"a1": {"type": "image", "link": "any://f/<spaceId>/<fileId>"}}}'

# delete (own only)
curl -X DELETE http://127.0.0.1:2046/v1/spaces/$SP/objects/$CHAT/chat/messages/$MSG

# toggle a reaction (no body)
curl -X POST http://127.0.0.1:2046/v1/spaces/$SP/objects/$CHAT/chat/messages/$MSG/reactions/👍
```

The same from the CLI: `any chat send $SP $CHAT --text "hello" [--reply-to MSG] [--agent-name NAME --agent-debug-link L --agent-done=false]`, `any chat edit …`, `any chat delete …`, `any chat react $SP $CHAT $MSG 👍`. `--file -` reads message text from stdin.

Edit replaces `text` and bumps `modifiedAt`; `attachments`, when present, replaces the whole map. `text` is required and may be empty only while the message keeps an attachment (`400 chat.text_required` otherwise); delete tombstones the record. Both answer `403 chat.not_author` for anyone but the author and `404 chat.not_found` for unknown ids — and the handler enforces the same rules on changes arriving from peers, so a forged edit from another device is rejected at apply time, not just at the HTTP door.

A reaction toggle is a `$set` (add) or `$unset` (remove) on the single leaf `reactions.<emoji>.<callerId>`, and only the change's signer can write into their own leaf. Because the leaf is unique per (emoji, identity), two members reacting simultaneously can never corrupt each other's reaction. The timestamp is server-derived; sort by it client-side if you want arrival order.

## Reading and live updates

Open a chat view by subscribing — the stream's `snapshot` frame *is* your initial load; a separate up-front query only opens a gap/duplicate race against the first `changes` frame:

```bash
curl -N -X POST http://127.0.0.1:2046/v1/spaces/$SP/query/subscribe \
  -H 'Content-Type: application/json' \
  -d '{"objectId": "'$CHAT'", "dataset": "chat_messages", "sort": ["-_ver.id", "-id"], "limit": 50}'
```

Subscribe **descending** with a `limit`. The window holds the top of the sort, so with `-_ver.id` new arrivals enter it and the oldest drops out as `removed`; ascending would pin the oldest 50 forever. New messages arrive in `added` (with the full body in `doc`); edits and reaction toggles in `updated`; deletes (`deleted`) and messages leaving the window (`displaced`) in `removed`. Always set a limit — an unbounded subscribe risks overflowing the mailbox.

`_ver.id` is the record's position in the sync DAG — logical order, not wall-clock time — stamped once at creation and never bumped by edits. The messages one change creates share a `_ver.id`, so the sort and the cursor carry an `id` tiebreak. Page into history with a one-shot query from the oldest message you hold:

```json
{ "objectId": "<chatId>", "dataset": "chat_messages",
  "sort": ["-_ver.id", "-id"],
  "filter": { "$or": [
    { "_ver.id": { "$lt": "<oldest._ver.id>" } },
    { "_ver.id": "<oldest._ver.id>", "id": { "$lt": "<oldest.id>" } } ] },
  "limit": 50 }
```

Repeat until a short page; reverse each page client-side for oldest-at-top. The same body without the filter, against `/query`, is the point-in-time read when you don't want live updates.

## Timestamps

`createdAt`, `modifiedAt` and every reaction leaf are instants: `{"$date": "2026-05-01T21:00:00.000Z"}`. Unwrap the one key and compare instants to instants. Tolerate a bare number there too — a peer on an older build materializes the same message as unix seconds, and the wire format deliberately does not gate on it, because refusing the change would stop messages syncing to protect a field's shape:

```js
const ms = v && typeof v === 'object' ? Date.parse(v.$date) : v * 1000;
```

## Read tracking

> **Why it matters.** Unread state in a hosted messenger is a server-side table the operator can read. Here it is computed by the SDK on your own device from the CRDT, synced only across your account's devices, and never encoded into the protocol at all — there is nothing for another member to observe.

The SDK maintains, per message, the local flags `unread`, `unreadMention` (the message's `mentions` contains you) and `unreadReactions` (only ever set on messages **you authored** — a reaction is a signal to the author). Per chat, it maintains counter properties on the chat object's row, under the `chat` module namespace (`chat.<property>`, not top-level):

| Row path | Scope | Meaning |
|----------|-------|---------|
| `chat.unreadCount` | local | unread messages |
| `chat.unreadMentions` | local | unread mentions of you |
| `chat.unreadReactionsCount` | local | unread reactions on your messages |
| `chat.notifyMode` | account | per-chat push preference: `all`, `mentions` or `none`; absent means inherit the space's `settings.notifyMode` (see [push](../notifications/push.html)) |

A counter is absent until first materialized — treat absent as 0, and read it at `chat.unreadCount`, never top-level (a top-level path reads 0 forever). Rules that follow:

- **Never count unread client-side.** Badge from the row; filter messages with `{"unread": true}`.
- **Your own messages are born read** on every one of your devices. Never call a read endpoint after sending. The exception is an agent's `done: true` message: signed with your key, but unread on all your devices until you read it, so "your agent replied" badges like any other message.
- Edits never re-flag `unread`. The one exception is mentions: an edit whose new text mentions you sets `unreadMention`, and repeated re-edits collapse into one live mention entry.
- Reactions badge the message's author, nobody else. A reaction added and removed before you looked leaves no trace.

**Marking read — the viewport rule.** `…/:msgId/read` means "I have seen this message and everything above it" (in `_ver.id` order). Track the newest fully visible message; when it changes and stays visible for about a second, POST that one call. On opening a chat scrolled to the bottom, that clears the chat; reserve `read-all` for an explicit "mark as read" affordance — don't fire it merely because the chat opened. `…/:msgId/reactions-read` clears unread reactions on one message, which `/read` can never cover because a reaction is a change ordered after its target. Mark the visible messages read first: under the hood it also marks read the reaction's causal ancestry, i.e. unread messages the reactor had already seen. All three return `204`, are idempotent and forward-only, work offline, and sync across your devices — flags clear and counters drop as ordinary `updated` frames on your subscription, whichever device did the marking.

**The unread divider.** The first unread message is one index-backed query:

```json
{ "objectId": "<chatId>", "dataset": "chat_messages",
  "filter": {"unread": true}, "sort": ["_ver.id", "id"], "limit": 1 }
```

Unread can appear mid-history: a message written offline by another member can slot between messages you already read once it syncs, so there can be more than one unread region and `unreadCount` can be nonzero while the bottom of the chat is read. The divider query finds the first region wherever it is.

## Mentions

A mention is a markdown link whose destination is an identity URI (see [links](links.html)):

```
Hey [Zarko](any://u/<identity>), take a look
```

The server derives `mentions: ["<identity>", …]` on every message at write time from two sources: every `any://u/…` link in the text (deduped, first-occurrence order; the legacy `any://m/<spaceId>/<identity>` form counts too) and — because a reply is a ping — the replied-to message's creator. Clients never write the array; text is the source of truth, so a spoofed array can neither silent-ping nor suppress a real ping. It is capped at 64 identities, and the reply fold-in always survives the cap. "All my mentions" and "my unread mentions" are the same shapes as the unread queries: `{"mentions": "<myIdentity>"}` sorted `["-_ver.id", "-id"]`, and `{"unreadMention": true}` sorted `["_ver.id", "id"]` with `limit: 1`. Self-mentions list you (an objective fact of the message) but never badge you, except on an agent's `done: true` message, which counts like anyone else's.

Every `any://` reference in a message — text links and mentions, each attachment's `link`, the agent's `debugLink` — also lands in the server's link index, so "which messages mention this member" or "which messages link this page" is a backlinks read (see [objects](../database/objects.html#links-and-backlinks)).

## Chat list and notifications

Each chat object's row already carries its counters, so a chat list is a plain objects query — `{"sort": ["-chat.unreadCount", "-id"]}` sorts unread-first, and a thousand chats cost one query. Do **not** subscribe to every chat to detect new messages. One bounded space-wide objects subscription covers every chat with something unread:

```json
{ "filter": {"$and": [
    {"$or": [{"chat.unreadCount":          {"$gt": 0}},
             {"chat.unreadMentions":       {"$gt": 0}},
             {"chat.unreadReactionsCount": {"$gt": 0}}]},
    {"any.collections": {"$nin": ["bin", "template"]}}]},
  "sort": ["-modifiedAt", "-id"],
  "limit": 1000 }
```

The SDK writes the counters as local-scope values on whichever row hosts the chat — an ordinary chat object, the general chat's root, a user type's own row — so the filter needs no list of chat-declaring types; the bin clause is the one every ordinary list carries. A counter is absent until it first turns non-zero, and absent never matches `$gt: 0`. A counter write never bumps `modifiedAt`. A counter write re-evaluates the filter: 0 → N arrives as `added`, a change between non-zero values as `updated`, every counter back at 0 as `removed` with reason `filtered-out`. Keep `limit` above the number of chats with something unread; the window then holds every one of them.

A frame that touches one of the three counters — a row `added`, a counter moving up or down, a row `removed` — says the unread set of that chat changed: something arrived, something left, or both. Do two things on every such frame.

**Ask the feed what arrived:**

```bash
curl "http://127.0.0.1:2046/v1/spaces/$SP/read-state/unread?cursor=$CURSOR&limit=100"
# → { "changes": [ { "objectId": "<chatId>", "dataset": "chat_messages",
#                    "recordIds": ["<msgId>"], "tags": ["message"], "changeId": "<changeId>" } ],
#     "cursor": "<cursor>" }
```

Each change is one thing that became unread on this device after the cursor and still is, oldest arrival first: `objectId` is the chat, `recordIds` the message it touched, `tags` the reason.

| tags | what happened |
|---|---|
| `message` | a new message |
| `message`, `mention` | a new message that mentions you |
| `mention` | a message that mentions you was edited |
| `reaction` | someone reacted to your message |

Fetch the messages by id (`{"id": {"$in": [...]}}` on the chat) for the notification text, and keep the returned cursor. A page as long as the limit in effect — yours, at most 1000 — may have more behind it: call again.

Keep one notification per message: a change for a message whose notification is showing updates it. An edit of a message that mentions you is a change every time — a typo fix counts, and so does an edit of a message that mentioned you from the start. A `reaction` change names the message only; the feed does not say who reacted or with which emoji.

The feed covers every chat of the space, so drop a change instead of showing it when its chat is open and visible, when the chat is in `bin` or `template` (the subscription leaves those out, the feed does not), or when the chat is muted — its notify mode is `none`, or it is `mentions` and the change carries no `mention` tag. The mode is `chat.notifyMode` when that is `all`, `mentions` or `none`, otherwise the space's `settings.notifyMode`, otherwise `all`.

**Check what left.** A notification is over when its message is deleted or carries none of `unread`, `unreadMention` and `unreadReactions`. Re-check a chat's notifications when one of its counters fell. `removed` (`filtered-out`: nothing unread any more, or the chat moved to `bin` or `template`; `deleted`: the chat is gone) ends all of them, and so does the space going away.

The cursor is all the client keeps to know what is new — one per space, held in memory. Make the first call without one, before subscribing: it returns no changes and a cursor at the present, so nothing already unread on this device is shown. Send back the cursor the last call returned; it is opaque and the server keeps nothing between calls. Keep one call in flight per space. Don't persist the cursor across app starts, or everything that arrived while the app was closed is shown. It stays valid across a resubscribe and a server restart; when the account's local store was rebuilt, the server answers an old cursor as it answers none.

The feed orders changes by arrival on this device, which `_ver.id` cannot do: a message another member wrote offline merges between messages you already have, and an edit-added mention or a reaction creates no message at all. What that means at the edges:

- **A device that is catching up lists history.** Freshly linked, or back online, it applies old changes as they reach it. What the account has not read is listed. What it read on another device is listed too until that read position arrives here; the counters then fall and the check above ends those notifications. How many of them to show is the client's call; the cursor moves on either way.
- **Flags and counters trail the feed.** The feed lists a change as soon as it is applied. The flags and counters follow in a debounced pass (50 ms, plus the pass itself), so a check made in between finds an unread message without a flag.
- **A still counter fires no frame.** When something leaves a chat's unread set in the same pass as something enters it and the counter ends where it was, no frame fires. The arrival is listed by the next call, whenever another frame causes one.

On start, make the first feed call, subscribe, take the snapshot as the badge set, then call the feed again: it returns what arrived in between.

On any `closed`, resubscribe and let the new snapshot replace the badge set. Then check every notification that is showing and call the feed with the cursor you hold.

Total live surface for a desktop client: one objects subscription per space, one `/query/subscribe` for the open chat, and one feed cursor per space in memory.

`chat_messages` keeps no [version history](../database/version-history.html): the `/history` endpoints never list chat changes, and there is no per-message edit timeline — clients render live records only (an edit replaces `text` and, when sent, `attachments`; a delete tombstones).

## Things not to do

- Don't call read endpoints on message receipt, on notification display, or unconditionally on chat open — only on actual visibility.
- Don't maintain your own read cursor or counters in client storage; the SDK's state is the durable, multi-device one.
- Don't decide what is new from `_ver.id`: it is a message's place in the chat, not when it arrived. The unread feed is the only source of "became unread".
- Don't infer other members' read state: there is none.
- Don't write `unread` or the counter properties — they are SDK-owned local fields and writes are rejected.
