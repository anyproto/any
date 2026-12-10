---
title: Database
description: How data is organised in any — spaces, objects, types, datasets — and the one query primitive that reads all of it.
group: Core Platform
order: 0
---
# Database

Any is a document database that lives on your device, syncs through an end-to-end-encrypted network, and merges concurrent edits with CRDTs. Every **space** holds **objects** (each with one **type**, any number of **collections**, property values, and per-object **datasets**), plus the **type** and **collection** definitions themselves — see [Data model](data-model.html) for the full schema layout.

## One read path, many write paths

Reads always go through the windowed query primitive: `POST /v1/spaces/:spaceId/objects/query` for the cross-object `objects` storage collection, `POST /v1/spaces/:spaceId/query` for one object's dataset, and `POST /v1/spaces/:spaceId/datasets/query` for a [shared dataset](runtime-datasets.html#shared-datasets) across its objects. Each has a `/subscribe` twin that returns the same snapshot plus a live stream of changes (see [Subscribe](../realtime/subscribe.html)). Writes go through purpose-built endpoints — property set, generic `/modify`, and the modules' own handlers — and each returns the same `{versionId, changeId, recordIds}` receipt; object create answers with the new `objectId`.

> **Why it matters.** There is no server between you and your data. Queries run against a local any-store database, so a read is a local disk read, a write is immediately visible, and both work offline. Sync and merge happen underneath — the query you ran a second ago keeps answering while peers catch up.

## Where to start

1. [Spaces](spaces.html) — create one, read its metadata, understand its lifecycle.
2. [Objects](objects.html) — create objects with a type, file them under collections, delete them.
3. [Types and properties](types-and-properties.html) — define the shape of your data.
4. [Collections](collections.html) — file objects under facets that add columns.
5. [Reading data](reading-data.html) — the filter grammar, sort, paging.
6. [Writing data](writing-data.html) — property writes, `/modify` ops, the write receipt.

<div class="cards">
<a href="data-model.html"><strong>Data model</strong><span>One type, N collections and N datasets per object; schemas and scopes.</span></a>
<a href="spaces.html"><strong>Spaces</strong><span>Create, list, update and delete the encrypted containers your data lives in.</span></a>
<a href="objects.html"><strong>Objects</strong><span>Documents with one type, any number of collections, properties and per-object datasets.</span></a>
<a href="types-and-properties.html"><strong>Types and properties</strong><span>Declare types, parts, and property definitions — pins, patches, kind changes, and removal.</span></a>
<a href="collections.html"><strong>Collections</strong><span>File objects under facets (including nested collections) — the wiki, the sidebar, the bin, your own.</span></a>
<a href="templates.html"><strong>Templates</strong><span>Pre-filled objects of a type, copied with one key on create; duplicate and save-as-template.</span></a>
<a href="data-types.html"><strong>Data types</strong><span>Kinds, the xFormat descriptor, the <code>{"$date": …}</code> instant, and the synced / local / account scopes.</span></a>
<a href="reading-data.html"><strong>Reading data</strong><span>Mongo-style filters, sort, limit/offset and cursor paging through /query.</span></a>
<a href="writing-data.html"><strong>Writing data</strong><span>Property writes, /modify ops, batch upsert, local-scope writes, and ModifyResult.</span></a>
<a href="indexes.html"><strong>Indexes</strong><span>What is indexed, what is a scan, and how to keep hot queries cheap.</span></a>
<a href="runtime-datasets.html"><strong>Runtime datasets</strong><span>Declare a dataset schema on a type at runtime and have every peer enforce it.</span></a>
<a href="aggregation.html"><strong>Aggregation</strong><span>MongoDB-style pipelines over objects or a dataset.</span></a>
<a href="version-history.html"><strong>Version history</strong><span>List changes, diff versions and view an object as it was.</span></a>
<a href="system-fields.html"><strong>System fields</strong><span>The derived row-root stamps, scopes, and the <code>_ver</code> / <code>_deletedAt</code> metadata on every record.</span></a>
<a href="derived-objects.html"><strong>Derived objects</strong><span>Deterministic object ids that every device computes offline.</span></a>
</div>
