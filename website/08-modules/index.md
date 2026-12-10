---
title: Modules
description: The CRDT modules Any ships with — chat and editor blocks — the type parts that declare them, the built-in hidden types, and the any:// link grammar that ties records together.
group: Core Platform
order: 0
aliases:
  - /types/index.html
---
# Modules

Any is a general database, but some shapes are so common — and so hard to get right as a CRDT — that the server ships them ready-made as **modules**. A chat is the `chat` module. A block-structured document body is the `editor` module. Both live in the same encrypted space data as everything else, sync with the same engine, and are read with the same query and subscribe primitives.

## Types, parts and modules

A module is not a type. A **type** is properties plus **parts** — the display units a client renders for an object of that type — and each part owns one or more datasets that a module serves. A type declares "my objects have a body" with a part whose dataset names the editor module; "my objects are a conversation" with a part naming the chat module. The record shape, validation and merge rules of that storage collection are the module's, enforced on every peer; the server keeps bespoke endpoints for **writes** only — send a message, patch a block — because the write side is where authorization and derivation happen (who may edit, what gets stamped). **Reads always go through the generic query primitive**: `POST /v1/spaces/:spaceId/query` with the storage collection name, and `…/query/subscribe` for live updates.

Parts are a **type's** alone. A collection — what an object is filed under — carries property definitions and nothing else, so it never brings a body, a chat or a records dataset with it ([Collections](../database/collections.html)).

```bash
# a document type: one part with the editor module's canonical dataset
curl -X POST http://127.0.0.1:2046/v1/spaces/$SP/types/$DOC/parts \
  -H 'Content-Type: application/json' \
  -d '{"key": "body", "datasets": [{"module": "editor"}]}'
```

| Module | Storage collection | Writes via | Reads via |
|------|---------|-----------|-----------|
| `chat` | `chat_messages` (canonical) | `…/objects/:objectId/chat/messages[…]` | `/query` with `"dataset": "chat_messages"` |
| `editor` | `editor_blocks` (canonical), or `<typeId>_<key>` for a part with its own editor | `…/objects/:objectId/editor/:collection/blocks[…]` and `…/editor/:collection/markdown` | `/query` with `"dataset": "<collection>"` |
| `records` | `<typeId>_<key>` | generic `/modify` and `/upsert` | `/query` with `"dataset": "<collection>"` — [Runtime datasets](../database/runtime-datasets.html) |

The dataset's `key` decides the storage collection. A module dataset with **no key**, or keyed by the module's canonical name, is the module's **canonical** storage collection: every type that declares the editor this way writes the same body, so retyping an object from one document type to another keeps its body instead of stranding it. **Any other key** is a **namespaced** dataset (`<typeId>_<key>`) that belongs to one type — a meeting's `summary` editor next to its notes. Chat admits its canonical dataset only; `records` has no canonical storage collection, so a records dataset always names a key. An object holds a storage collection only while its type declares the part that owns it: a write without it is `400 dataset.not_declared`, and no write sets a type for you.

The `any://` link grammar is not a type, but it is the glue between them: a mention in a chat message, an image in a document and a citation of a property value are all `any://` URIs in markdown link destinations.

> **Why it matters.** A hosted backend gives you a `messages` table and lets you figure out concurrent edits, reactions and unread counts yourself — on a server you trust with plaintext. Here every message is an encrypted CRDT record: two members reacting at the same instant cannot corrupt each other, an edit made offline merges when the device reconnects, and unread state is computed on-device and never leaves your account.

## One read path, one wire shape

Because reads are generic, everything you know about [reading data](../database/reading-data.html) applies to built-in types unchanged: filters, sorts, paging, `includeTotal`, and the windowed [subscribe](../realtime/subscribe.html) stream with its `snapshot` → `changes` frames. A chat client is "a subscription sorted `["-_ver.id", "-id"]` with a limit"; a document view is "a subscription sorted `["nav.pos", "id"]`", read whole.

Every write endpoint returns the same small result instead of the record body:

```json
{ "versionId": "…", "changeId": "…", "recordIds": ["<record id>"] }
```

`recordIds[0]` is the id the server derived for a newly created record. Read the record back through the query path — or, better, let your open subscription deliver it.

## Where the objects come from

Modules reach ordinary objects through their one type. A document is an object whose type is a document type — the built-in `page`, or your own user type with an editor part — and blocks in `editor_blocks`. A chat is an object whose type has a part declaring the chat module — your own user type, next to an editor part or alone, or the catalog's general chat ([the general chat](../collaboration/catalog.html#the-general-chat)), a derived root that declares its own type and hosts its own messages, so every device and member computes the same conversation. There is no built-in `editor` or `chat` type: a client's own document type is registered as a bundle, so every device converges on one definition instead of each minting its own.

## The other built-ins

`page` has one registered sibling type and three registered **collections**. All four are hidden (`GET …/types` and `GET …/collections` list them only with `?includeHidden=true`), static, and never stamped onto an object for you — an object opts in:

- **`dataview`** (type) holds saved views over a host object — a type or collection definition, or any other object. A dataview is its own object: `POST …/objects` with `{"type": "dataview", "initialProperties": {"dataview": {"host": "<hostId>"}}}`, and its `dataviews` dataset has one record per table on the host, its `views` dataset one record per view (`dataview`, `name`, `pos`, `layout`, an opaque `query` and column settings). Both are plain records datasets written through `/modify` and read through `/query`; find a host's views with `{"any.type": "dataview", "dataview.host": "<hostId>"}`.
- **`miniapp`** (collection) is the sidebar: `bundle` names the installed bundle an entry runs (absent on an object the user pinned), `pos` orders the sidebar, `hidden` takes it out without uninstalling. See [Apps](../tutorial/apps.html).
- **`bin`** (collection) is move-to-bin: `POST …/properties/:objectId/collections/bin` stamps `bin.movedAt` / `bin.movedBy` in the same change, the matching `DELETE` restores and clears them. See [Collections](../database/collections.html).
- **`template`** (collection) marks template objects copied on create with `from`: `template.title` and `template.version` describe the template, and `POST …/objects` stamps `any.template` on the created copy. See [Templates](../database/templates.html).

<div class="cards">
<a href="chat.html"><strong>Chat</strong><span>A complete messenger on one CRDT dataset: send, edit, react, mentions, private read tracking, unread counters.</span></a>
<a href="editor.html"><strong>Editor</strong><span>Block-structured documents: atomic block writes, fields, and live subscriptions.</span></a>
<a href="markdown.html"><strong>Markdown import &amp; export</strong><span>Lossless markdown bridge over editor blocks: GET, PUT with <code>ifVersion</code>, PATCH edits, and append.</span></a>
<a href="page.html"><strong>Page</strong><span>The built-in <code>page</code> and how your own document type is declared — a type with an editor part — and the fields a page is made of.</span></a>
<a href="links.html"><strong>Links</strong><span>The canonical any:// grammar for objects, records, mentions, spaces, property values and files, and the link index behind backlinks.</span></a>
</div>
