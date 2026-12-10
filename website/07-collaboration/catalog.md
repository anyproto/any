---
title: Catalog
description: The server's embedded usecase catalog — setup, supersedes resolution, and the built-in bundles for wiki, chat, bookmarks, overview, and collections.
order: 60
---
# Catalog

The well-known apps that ship with Any — the wiki, Collections, journal, meetings, tasks, bookmarks, people, CRM, the general chat, and the space Overview — are [bundles](bundles.html) in a catalog embedded in the server, under `system:<name>/v<n>` ids. A **usecase** is a set of those bundles plus the usecases it `requires`. The catalog declares every type, collection, property, and dataset its apps use so every client, device, and agent resolves the same ids instead of minting competing schemas.

## Endpoints

```
GET  /v1/catalog                    → 200 { usecases: [...] }
GET  /v1/catalog/:usecaseId         → 200 usecase             404 catalog.not_found
POST /v1/catalog/:usecaseId/setup   → 200 { usecase, bundles: [...] }      body { spaceId }
```

```bash
any catalog list
any catalog get bookmarks
any catalog setup bookmarks "$SPACE"
```

Setup walks the dependency closure (dependencies first) against one pass of the [registry gate](bundles.html#the-registry-gate) and runs adopt-or-install per bundle. It is idempotent: a failure names the step in `details.bundleId` while earlier steps stand, so retrying resumes.

Each reply entry carries the registry row (`bundle`), `installed`, and — for a bundle declaring a definition — `typeId` or `collectionId` plus `properties` (`xKey` → property id). If an existing type or collection already holds a catalog `xKey`, setup returns `409 type.xkey_conflict` with `details.existingTypeId` or `details.existingCollectionId` and the rename instruction to free the handle (`POST …/properties/<id>/set/type` or `…/set/collection` with `{"patch":{"xkey":"<new handle>"}}`). Type/collection creation, client bundle ensure, and handle renames all refuse reserved catalog handles. Check which usecases a space already has via `GET /v1/spaces/:spaceId/bundles`.

## Types, collections, and supersedes

Each catalog bundle declares either a `type` (parts, layout, columns) or a `collection` (columns only), never both:

- **Types** bring a layout or part of their own: `profile`, `task`, `bookmark`, `meeting`, and `general-chat`.
- **Collections** add schema columns to objects (naming their row type in `meta.defaultType`): `wiki`, `journal`, `person`, `organization`, `deal`, `project`, `area`, `bookmark_folder`, and the role facets `contact`, `investor`, `customer`, `partner`, `vendor`, `cofounder`, and `candidate`. For example, a contact is a `profile` filed under `person` and `contact`; deals, projects, bookmark folders, and journal entries are `page`s.

A bundle may **supersede** an older version in its usecase: a space that already installed the superseded bundle keeps it and never receives the replacement, while fresh spaces install only the new bundle. Supersedes groups are decided atomically (e.g. an older space keeps `system:person/v1` as a type, while newer spaces get `system:person/v2` as a collection alongside `system:profile/v1`). `GET /v1/catalog` marks replaced entries `superseded: true`; inspect the setup reply for the active `typeId` or `collectionId`.

## Built-in usecases

### Bookmarks

```bash
any catalog setup bookmarks "$SPACE"
```

Setup installs `system:bookmark-folder/v1`, `system:bookmark/v1`, and `system:bookmarks/v1`. A bookmark uses the `bookmark` type and layout with an editor body for reader notes, storing its URL, folder relation, archived flag, and order within the folder (unfiled, non-archived items sit in Inbox). Folders are `page`s filed under `bookmark_folder` with `parent` and `position` properties. The app root is a `page` filed under `miniapp` with `miniapp.bundle = "system:bookmarks/v1"`. List bookmarks with `{"any.type": "<bookmarkTypeId>"}`.

### The general chat

```bash
curl -s -X POST http://127.0.0.1:2046/v1/catalog/general-chat/setup \
  -H 'Content-Type: application/json' -d '{"spaceId": "'$SPACE'"}'
```

`general-chat` installs the space's well-known conversation on a [derived root](bundles.html#derived-roots) (`system:general-chat/v1`) so every device and member computes the same `rootId`, even in a 1-1 space. Use `bundles[0].bundle.rootId` as the [Chat](../modules/chat.html) object id. Any other type or bundle can also declare its own `chat` part.

### The Overview

```bash
any catalog setup overview "$SPACE"                                           # writer, on first change
curl -s http://127.0.0.1:2046/v1/spaces/$SPACE/bundles/system%3Aoverview%2Fv1   # reader
```

`overview` holds a space's shared Overview layout — widgets, sections, order, and opening defaults. Creating clients normally set it up alongside `wiki` and `general-chat`; readers inspect the registry and fall back to client defaults when absent.

It hosts one records dataset, `<rootId>_entries`, with one record per entry keyed by role: `settings`, `w:chat`, `w:object:<objectId>`, `s:bin`, `f:<token>` (collection folder), or `t:<collectionId>` (collection placement). Entries order by lexid `pos` then record id, soft-delete with `removed: true` (`DELETE` answers `409 dataset.undeletable`), and subscribe live on the root object.

> **Why it matters.** Representing a space's Overview as one record per widget or section lets two members rearrange the same layout offline and merge field by field rather than clobbering each other's config blob.
