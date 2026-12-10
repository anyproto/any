---
title: Markdown import & export
description: Read a document as markdown, replace it wholesale, patch it by quoting text, or append — a lossless bridge over the editor's block records.
order: 25
aliases:
  - /database/markdown-import-export.html
---
# Markdown import & export

A document's body is a tree of atomic block records in an [editor](editor.html) storage collection — `editor_blocks` for the canonical body, `<typeId>_<key>` for a part with its own editor; the routes name it as `:collection`, the examples use `editor_blocks`. The markdown routes are a lossless bridge over that storage collection: `GET` renders the blocks to markdown, `PUT` parses markdown and diffs it against the current blocks, `PATCH` applies quoted-text replacements server-side, and `append` adds a fragment at the tail without reading the document. They exist for "Export as .md" / "Import .md" flows, LLM tooling, and any caller that doesn't want to walk the block tree.

```
GET   /v1/spaces/:spaceId/objects/:objectId/editor/editor_blocks/markdown          render blocks → markdown
PUT   /v1/spaces/:spaceId/objects/:objectId/editor/editor_blocks/markdown          parse markdown → diff → block ops
PATCH /v1/spaces/:spaceId/objects/:objectId/editor/editor_blocks/markdown          oldText → newText replacements
POST  /v1/spaces/:spaceId/objects/:objectId/editor/editor_blocks/markdown/append   append at tail, no read or diff
```

All four write through the same block write path a per-block edit would, so the same live events fire on that storage collection and other clients update in place. The object's type must declare the part that owns it (`page` declares `editor_blocks`) — a write otherwise is `400 dataset.not_declared` — and a `:collection` the space does not serve is `404 dataset.not_found`.

## Export — `GET`

```sh
curl http://127.0.0.1:2046/v1/spaces/$SPACE/objects/$OBJ/editor/editor_blocks/markdown
# → {"content": "# Title\n\nFirst paragraph…", "version": "…"}
```

Returns `{"content": "<markdown>", "version": "<version>"}`: every top-level block rendered to its canonical markdown and joined with a blank line, plus the version of that state ([Saving an edited body](#saving-an-edited-body--ifversion)). Block `text` holds inline markdown only; block-level structure (headings, list items, checkboxes) comes from the block's `type` and `style`. A code block renders with a backtick fence one longer than the longest run of three or more backticks in its text, and three at least, so no line of its text closes it.

Front matter — a first line exactly `---`, then lines that are each blank or YAML-shaped — a key line (a bare key of letters and digits in any script, `_`, `.` and `-`, no spaces, or a quoted key, then `:` and a space or the end of the line), a `- ` list item, or an indented line — the first of them a key line, up to a line exactly `---` or `...`, with at most 64 KiB between the delimiters — is one `front_matter` block whose `text` is the lines between the delimiters, verbatim; it renders between two `---` lines, so a `...` closer reads back as `---`. Only a whole-document write (`PUT`, `PATCH`) recognises it, and only on the first line: anywhere else, with any other line before the closer (a heading, a list or quote marker, a table row, prose, a fence; a blank second line makes the `---` a divider), without a closer, over the size, or in content appended to a page that already has blocks those lines are ordinary markdown. A `front_matter` block that is not first, or whose text would not read back as front matter, renders as a `yaml` code block, and the next whole-document save of that rendering stores it as one. A page whose first block opens with `---` but is not front matter renders a lone `---` block that would close it as `***`. Its GET can still read back as front matter when the rendering is YAML-shaped up to a later line that is exactly `---` or `...` — a list item written `* x` renders as `- x`, a paragraph `---\na: b\n---` becomes the first block once the block above it is deleted. Re-saving that GET converts those blocks into one `front_matter` block once; after that it is stable.

## Import — `PUT`

```sh
curl -X PUT http://127.0.0.1:2046/v1/spaces/$SPACE/objects/$OBJ/editor/editor_blocks/markdown \
  -H 'Content-Type: application/json' \
  -d "$(jq -n --rawfile md doc.md '{content: $md}')"
# → {"inserted": ["blk_…"], "updated": [], "deleted": ["blk_…"], "unchanged": 12, "version": "…"}
```

The server parses the markdown, diffs against the current block tree by type + position + text, and emits per-block create / update / delete ops. Unchanged blocks keep their ids. Re-`PUT`ting what `GET` returned writes nothing — `unchanged` equals the block count — apart from the front matter cases under Export.

A heading's closing sequence — a trailing run of `#` that is its whole text or follows a space or tab — is dropped, so `## Title ##` stores `Title`. A run that ends a word (`## Learn C#`) or follows a backslash (`## Title \#`) is text and is kept. A heading whose text ends in a run that would read as a closing sequence renders with a real closing sequence after it (`Title ##` renders as `## Title ## ##`), so the next `PUT` drops the added run and keeps the text as stored.

## Saving an edited body — `ifVersion`

`PUT` makes the stored body equal `content`, so a save built from an older read would revert every change made since. A caller that edits what it read sends that read's `version` as `ifVersion`; the server writes only while the document is still at it:

```sh
curl -X PUT http://127.0.0.1:2046/v1/spaces/$SPACE/objects/$OBJ/editor/editor_blocks/markdown \
  -H 'Content-Type: application/json' \
  -d "$(jq -n --rawfile md doc.md --arg v "$VERSION" '{content: $md, ifVersion: $v}')"
# → {"inserted": [], "updated": ["blk_…"], "deleted": [], "unchanged": 11, "version": "…"}
```

When the document moved on, nothing is written and the reply is `409`:

```json
{ "error": { "code": "markdown.conflict",
             "message": "the body changed — merge details.content and retry with details.version",
             "details": { "content": "# Title\n\n…", "version": "…" } } }
```

Merge your edit into `details.content` and `PUT` again with `ifVersion` set to `details.version`. A `200` returns the version of the body as saved, which is the next save's `ifVersion`, so consecutive saves chain without a `GET`.

A save is one change, written only if the document is unchanged since the read it was computed from; the check and the write are one step under the object's write lock. Any write landing in between — another save, a `…/blocks` call, a change from another device — gets a save carrying `ifVersion` a `409` with nothing written, so two saves carrying the same `ifVersion` never both land. A save without `ifVersion` is redone against the new state instead, and when other writers keep landing first its last attempt is written without the check.

A version holds within one run of the server: after a restart — a crash included — a version from before it may match a different state. When `startedAt` in `GET /v1/health` changes, `GET` the document again before the next save.

`version` moves on every write to the document's block records — text, style, a field the markdown does not render, a nested block, a delete — and never on a read. It is opaque and valid only against the server that issued it.

## Targeted edits — `PATCH`

For callers that know the *text* they want changed but not the block ids. Each `oldText` must already be in the document:

```sh
curl -X PATCH http://127.0.0.1:2046/v1/spaces/$SPACE/objects/$OBJ/editor/editor_blocks/markdown -H 'Content-Type: application/json' -d '{
  "edits": [
    { "oldText": "- [ ] Children of Time", "newText": "- [x] Children of Time" },
    { "oldText": "typo", "newText": "fixed", "replaceAll": true }
  ] }'

any editor edit $SPACE $OBJ --old '- [ ] Children of Time' --new '- [x] Children of Time'
any editor edit $SPACE $OBJ --edits @edits.json
any editor edit $SPACE $OBJ --collection "${TYPE}_summary" --old 'draft' --new 'final'
```

The server renders the current canonical markdown (the exact bytes `GET` returns), resolves every edit against it, splices, and feeds the result through `PUT`'s diff. A checkbox tick therefore lands as a single `$set style.checked` on one block; ids and untouched blocks stay stable; the reply is `PUT`'s shape without `version`.

Matching rules:

- Every `oldText` matches against the original document, independently of the other edits; matched regions must not overlap.
- Without `replaceAll` the match must be unique. `newText` may be empty (deletes the text). Deleting a whole block takes one blank-line separator with it, so neighbours end up adjacent.
- Exact match first; on zero hits a whole-line fuzzy fallback folds unicode punctuation to ASCII (curly quotes, dashes, NBSP; NFKC) and ignores trailing whitespace. A mid-line fragment is never fuzzy-matched — re-`GET` and quote exactly.
- All-or-nothing: any failing edit rejects the whole request and nothing is written. A request whose result is byte-identical to the current document is a `200` no-op, but repeating an edit that already applied is not: the `oldText` is gone, so the retry answers `400 markdown.no_match`. After an uncertain retry, `GET` the document and check for `newText` before treating the edit as lost.

| Error | Meaning / recovery |
|---|---|
| `markdown.no_match` | `oldText` not in the current rendering — `GET` and quote the exact text (`details.editIndex`) |
| `markdown.ambiguous_match` | more than one occurrence without `replaceAll` — add context or set `replaceAll` (`details.editIndex`, `occurrences`) |
| `markdown.overlapping_edits` | two edits matched intersecting text — merge them (`details.editIndices`) |

> **Why it matters.** `PATCH` replaces the client-side `GET → string-replace → PUT` read-modify-write. Because the match runs against the current state on the server, a stale quote fails loudly instead of silently reverting someone else's concurrent edit elsewhere in the document — and the caller ships O(edit) bytes, not O(document).

## Append — `POST …/append`

```sh
curl -X POST http://127.0.0.1:2046/v1/spaces/$SPACE/objects/$OBJ/editor/editor_blocks/markdown/append \
  -H 'Content-Type: application/json' -d '{"content": "## Turn 12\n\nAgent replied with…"}'
# → {"inserted": ["blk_…", "blk_…"], "updated": [], "deleted": [], "unchanged": 0}
```

Parses the content — as the start of the document, front matter included, when the page has no blocks yet; as a fragment otherwise — looks up only the tail position (one indexed query, never the existing block bodies), and creates the new blocks in a single change. Cost is O(appended content) regardless of document size — a run of N appends is O(N), where N `PUT`s would be O(N²). It is purely additive: no update or delete, it inserts no leading separator, and it happily creates a block identical to an existing one. Blank content is a `200` no-op. Use it for grow-by-append pages such as logs.

## Empty paragraphs

An empty paragraph is a real block — a `paragraph` record with `text: ""` — and blank lines are how the markdown routes carry it. `PUT` and `GET` apply the same rule, so they are exact inverses:

| Markdown | Blocks |
|---|---|
| `alpha\n\nbeta` | two blocks — one blank line is the separator |
| `alpha\n\n\nbeta` | two blocks with one empty paragraph between — every blank line beyond the separator is an empty paragraph |
| `\n\nalpha` | at either edge there is no separator, so every blank line is an empty paragraph |
| `alpha\n` | one block — a single trailing newline is a terminator, identical to `alpha` |
| `alpha\n\n` | one block plus a trailing empty paragraph |

> **Note.** This encoding is any's, not CommonMark's: every other markdown renderer collapses blank runs. Content that round-trips through an external tool or a paste loses its empty paragraphs unless that tool emits and parses blank runs the same way. `append` is the exception — blank lines wrapping a fragment are framing and dropped; empty paragraphs *between* the fragment's own blocks are kept.

## Reading blocks directly

The markdown routes are a transform, not a read path. Block records themselves are read through the per-object query surface with `dataset: "editor_blocks"`, sorted `["nav.pos", "id"]` and read whole, and watched through [subscribe](../realtime/subscribe.html):

```sh
any query-subscribe $SPACE $OBJ --dataset editor_blocks --sort nav.pos,id
```
