---
title: Editor
description: Block-structured documents in an editor storage collection — atomic block writes, live subscriptions, and a lossless markdown bridge for imports, exports and LLM edits.
order: 20
aliases:
  - /types/editor.html
---
# Editor

The `editor` module stores an object's body as a tree of atomic blocks: one CRDT record per block, ordered by a lexicographic position, nested by parent id. Two members editing different paragraphs merge cleanly; an offline edit lands as a per-block change when the device reconnects. On top of the block storage collection sits a markdown bridge, so tools that think in text — exporters, importers, LLM agents — never have to walk the tree.

An object holds an editor storage collection while its type declares the part that owns it ([modules](index.html)). Every editor route names that storage collection: `editor_blocks`, the canonical one an editor dataset with no key declares — the body every document type writes, so retyping between document types keeps it — or `<typeId>_<key>` for a part that wants an editor of its own (a meeting's `summary` next to its notes). A write into one the object's type does not declare is `400 dataset.not_declared`; one no editor part in the space declares is `404 dataset.not_found`. The examples below use `editor_blocks`.

## Blocks

One record per block in the object's editor storage collection:

```json
{
  "id":    "<auto-derived from changeId>",
  "_ver":  { "id": "<creation VersionId>" },
  "type":  "heading",
  "style": { "level": 2 },
  "text":  "**bold** inline markdown",
  "nav":   { "parentId": "", "pos": "<lexid>" }
}
```

| Field | Meaning |
|-------|---------|
| `_ver` | `_ver.id` is the block's creation marker, never bumped by an edit; an edit stamps `_ver.<path>` for the paths it wrote ([System fields](../database/system-fields.html)). |
| `type` | Required, ≤ 64 bytes. Known values: `paragraph`, `heading`, `list_item`, `check_list_item`, `code`, `quote`, `divider`, `html`, `table`, `image`, `front_matter` (a page's leading metadata block; `text` is the lines between its `---` delimiters, verbatim); any other non-empty string is accepted, so clients can add block kinds. |
| `style` | Open-ended object. Known keys: `level` (heading, 1–6), `ordered` and `number` (list_item; `number` omitted when 1), `checked` (check_list_item), `lang` (code). |
| `text` | **Inline** markdown only — bold, italic, inline code, links, strikethrough. ≤ 64 KiB per block. |
| `nav.parentId` | Parent block id; `""` for top-level. |
| `nav.pos` | Lexid ordering siblings. |

Block-level syntax — heading hashes, list bullets, code fences, quote prefixes — lives in `type` + `style`, not in `text`, so a client renders blocks structurally without re-parsing. An empty paragraph is a real block: a `paragraph` with `text: ""`.

## Reading and subscribing

Reads go through the generic per-object query with `dataset=editor_blocks`, sorted by position:

```sh
curl -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/query \
  -H 'Content-Type: application/json' \
  -d '{"objectId": "'$OBJ'", "dataset": "editor_blocks", "sort": ["nav.pos", "id"]}'
```

Records come back in flat `nav.pos` order, not depth-first — a client that wants the tree groups children under each `nav.parentId`. An object with no body yet returns an empty `records` array. For a live document view use the same body against `…/query/subscribe`: `added` carries the full block as `doc` plus its per-field ops, `updated` the post-apply doc and the triggering ops, `removed` just the id. The same frames fire whether the change came from a block PATCH, a markdown PUT, or another member's device — see [subscribe](../realtime/subscribe.html).

## Writing blocks

| Method | Path | Purpose |
|--------|------|---------|
| POST | `/v1/spaces/:spaceId/objects/:objectId/editor/editor_blocks/blocks` | create one block |
| PATCH | `…/editor/editor_blocks/blocks/:blockId` | `$set` / `$unset` fields on one block |
| DELETE | `…/editor/editor_blocks/blocks/:blockId` | tombstone one block |

Every write returns `{versionId, changeId, recordIds}`; `recordIds[0]` on create is the server-allocated block id.

```sh
# create — nav.parentId defaults to "" (top-level), nav.pos to the next lexid past the parent's last child
curl -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/objects/$OBJ/editor/editor_blocks/blocks \
  -H 'Content-Type: application/json' \
  -d '{"type": "check_list_item", "style": {"checked": false}, "text": "buy milk"}'
# → 201 { "versionId": "…", "changeId": "…", "recordIds": ["<blockId>"] }

# patch — each set key is a dotted path applied as one $set, each unset entry one $unset
curl -X PATCH http://127.0.0.1:2046/v1/spaces/$SPACE/objects/$OBJ/editor/editor_blocks/blocks/$BLK \
  -H 'Content-Type: application/json' \
  -d '{"set": {"style.checked": true, "text": "buy oat milk"}, "unset": ["style.level"]}'

# delete
curl -X DELETE http://127.0.0.1:2046/v1/spaces/$SPACE/objects/$OBJ/editor/editor_blocks/blocks/$BLK
```

CLI equivalents: `any editor blocks create $SPACE $OBJ --type paragraph --text "…" [--style JSON] [--parent ID] [--pos LEXID]`, `any editor blocks patch … --set JSON --unset PATH`, `any editor blocks delete …`. Every editor command takes `--collection` (default `editor_blocks`) to write a namespaced editor instead.

Patch semantics worth knowing:

- All ops in one PATCH land in a single change (one `versionId`). An empty patch is a no-op with an empty `versionId`.
- Dotted keys are field **paths**: `"style.level": 2` touches one sub-field; `"style": {"level": 2}` replaces the whole `style` object.
- Required fields (`type`, `nav.parentId`, `nav.pos`) cannot be unset — the handler rejects those ops while still applying the rest of the batch.
- Delete tombstones the record (sticky — the id cannot be re-created) and does **not** cascade to children; delete descendants explicitly or rewrite the body through the markdown PUT. An unknown block id is `404 blocks.not_found`.

> **Why it matters.** Because each field of each block is its own CRDT path, "tick this checkbox" is a single `$set style.checked` that merges with anyone else's edit to the same document — including a concurrent rename of the same block's text. No document-level lock, no last-writer-wins over the whole body.

## The markdown bridge

For import/export flows and LLM tooling that operate on text rather than walking the block tree, four routes wrap the same per-block CRDT write path on any editor storage collection (`editor_blocks` or `<typeId>_<key>`):

| Method | Path | Purpose |
|--------|------|---------|
| GET | `/v1/spaces/:spaceId/objects/:objectId/editor/editor_blocks/markdown` | render blocks to canonical markdown + `version` |
| PUT | `…/editor/editor_blocks/markdown` | parse markdown, diff against the tree, write delta (optional `ifVersion`) |
| PATCH | `…/editor/editor_blocks/markdown` | server-side `oldText → newText` replacements (fuzzy whole-line fallback) |
| POST | `…/editor/editor_blocks/markdown/append` | append a fragment at the tail in O(appended content) without reading the body |

See [Markdown import &amp; export](markdown.html) for `ifVersion` conflict handling (`409 markdown.conflict`), PATCH matching rules, front matter, and empty-paragraph blank-line encoding.
