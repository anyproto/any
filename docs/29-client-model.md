# The object model for clients — types, collections, properties

What a client needs to know to render a space and write into it, in the
order it needs it. Governing detail lives in the linked docs; this page
is the model plus the calls that follow from it.

## The model in one page

### Terms

- A **type** is what an object **is**. One per object, in `any.type`. It
  carries the layout, the parts and a set of property definitions.
- A **collection** is what an object is **filed under**. Any number per
  object, in `any.collections`. It carries property definitions and
  nothing else — no layout, no parts.
- A **storage collection** is where a dataset's records live: the
  `collection` field on a dataset definition, and the `dataset` value on
  reads and writes — `editor_blocks`, `chat_messages`, `<typeId>_<key>`.
  A place in the store, not something an object is filed under. A
  module's **canonical** storage collection (`editor_blocks`,
  `chat_messages`) is the one its dataset uses when it names no key;
  a dataset under any other key lives in `<typeId>_<key>`.
- A **shared dataset** is a `records` dataset declared `shared`: the
  records of every object of its type are readable together. A record
  still belongs to one object; its `id` is `<objectId>/<recordId>`.

A **space** holds objects. An **object** is a row in the space's
`objects` storage collection: an id, its one type, the collections it is
filed under, and one property-value group per **owner** — the type or a
collection — under `<ownerId>.<propId>`.

A **part** is a display unit a client renders, and parts belong to types
only. Each part owns datasets served by a **module** — `records` (a
declared schema), `editor` (document blocks), `chat` (messages). Content
lives in those datasets, one record per block or message, not in the
object row.

    object ──is a─────────▶ type ──has──▶ part ──owns──▶ dataset (module)
       └──filed under──▶ collection

    type and collections both define properties; the object holds one
    value group per owner.

A **usecase** is a set of well-known bundles the server installs on
request. A **bundle** is one root object under a permanent id
(`system:profile/v1`) that can be the sidebar entry, a definition and the
host of its own records — up to all three at once (§ Reading data).
Installing is idempotent and convergent: every device that asks lands on
the same root and the same property ids.

Three ids, never interchangeable:

| id | what it is | where it comes from |
|---|---|---|
| `typeId` / `collectionId` | content-addressed definition id | `GET …/types`, `GET …/collections`, catalog setup |
| `xKey` | the definition's or property's stable handle (`person`, `email`) | declared; resolved client-side |
| `propId` | content-addressed property id — **the write key** | `GET …/types/:typeId/properties`, `GET …/collections/:collectionId/properties`, catalog setup |

**Writes key by `propId`.** `xKey` is the label you resolve it by; it
never reaches storage. Keying a value by `xKey` is `property.not_found`.

## Startup: what a client does when it opens a space

1. `GET /v1/spaces/:spaceId/bundles` — the installed registry. On a
   space this device downloaded it answers `409 bundle.not_ready` until
   the registry has arrived; retry. A reply is definitive: no row means
   not installed.
2. `GET /v1/spaces/:spaceId/types?includeHidden=true` and
   `GET /v1/spaces/:spaceId/collections?includeHidden=true` — every
   definition, with `xKey`, the `hidden` / `builtIn` flags, and `layout`
   on the types. The flags are omitted when false, so read an absent key
   as false.
3. `POST /v1/spaces/:spaceId/objects/query/subscribe` with
   `{"filter": {"$and": [{"any.collections": "miniapp"},
   {"any.collections": {"$nin": ["bin"]}}, {"miniapp.hidden": {"$ne": true}}]},
   "sort": ["miniapp.pos", "id"], "limit": 50}` — the sidebar. It lists exactly the members
   of the `miniapp` collection: a row with `miniapp.bundle` is an
   installed app (the wiki, the general chat, contacts, …) and the bundle
   id says what to run; a row without one is an object the user pinned,
   rendered as the object it is. An app root that also declares a type or
   a collection is a member like any other — its definition marker sits
   in `any.type`, not in `any.collections`. An empty sidebar is a valid
   state (a joined space, a space another client made): render it and
   offer the catalog.

Do not install anything on open. The client that **creates** a space
sets its default usecases up right after `POST /v1/spaces`; every other
usecase is set up when the user asks for the feature (§ Usecases and
the catalog).

## Usecases and the catalog

`GET /v1/catalog` lists the usecases; `POST /v1/catalog/:usecaseId/setup`
with `{"spaceId": …}` installs one. Setup resolves the usecase's
`requires` closure in dependency order and adopt-or-installs each bundle:

    POST /v1/catalog/crm/setup
    → people (profile, person, organization) → contact → contacts → crm

The reply lists every bundle with `installed` (`true` = this call created
the root, `false` = adopted an existing one), the `typeId` or the
`collectionId` — whichever kind the bundle declares — and `properties`,
the **xKey → propId map**, which is what you cache. Setup is idempotent:
run it again and everything adopts. Run it on every device that needs the
feature; a second device adopts the first device's roots with
byte-identical property ids.

Evolution is additive. A catalog release that adds a property, a choice
option, a miniapp value or a bundle heals it onto an existing install on
the next setup; it never removes or renames what a space already has.

**A definition may be a type in one space and a collection in another.**
When a catalog definition changes kind, the old bundle stays declared
and the new one supersedes it: a space that has the old bundle keeps it,
and only a space set up afterwards receives the new one
([`28-well-known-bundles.md`](28-well-known-bundles.md) § Superseding).
Both carry the same xKey. So resolve a catalog definition by the bundle
id the registry holds and read which kind it is — the setup reply names
`typeId` or `collectionId`, never both — then list its objects by
`any.type` or by `any.collections` accordingly, and key its values by
that id either way. `person` is the worked case: a type (layout
`profile`) in a space that has `system:person/v1`, a collection of
`profile` objects in one that has `system:person/v2`.

**Anything your product ships belongs in the catalog, types and
collections included.** A well-known app declares the miniapp root AND
the types, collections, properties and datasets its content uses, so the
journal on a phone and the journal on a desktop are the same type with
the same ids, and an ingest agent writes where the reader reads. Minting
the definition client-side races on `409 type.xkey_conflict` and can end
with one device's entries invisible on the other — and deleting a
definition leaves its id on every object that carries it.

Full contract: [`28-well-known-bundles.md`](28-well-known-bundles.md).
Clients register their own bundles the same way through
`POST /v1/spaces/:spaceId/bundles` — favourites is the worked example
([`25-favorites.md`](25-favorites.md)).

## Types and collections

### Built-ins

`page` and `dataview` are registered **types**; `miniapp`, `bin` and
`template` are registered **collections**. All five resolve by their
literal id and are `hidden` — absent from the default listing unless
you pass `?includeHidden=true`. An object opts into them; nothing stamps
them.

- **`page`** (type) — part `body` owning the canonical
  `editor_blocks` storage collection and part `discussion` owning the
  canonical `chat_messages`. Set it to make an object a document.
- **`dataview`** (type) — saved views. A dataview is its own object of
  this type, pointed at the host its views are over
  ([`24-data-views.md`](24-data-views.md)).
- **`miniapp`** (collection) — the sidebar: `bundle` (the installed
  app's id, absent on a pinned object), `pos` (client-allocated lexid
  order), `hidden` (out of the sidebar, install kept). Pin = file the
  object under the collection, unpin = remove it.
- **`bin`** (collection) — `movedAt` + `movedBy`. Move and restore are
  `POST …/properties/:objectId/collections/bin` and the matching
  `DELETE`; one change carries the membership and both stamps, so a row
  is never half-marked.
- **`template`** (collection) — `title` + `version`. A template is an
  object of the type it is for, filed here; `POST …/objects` with
  `from` copies it and stamps `any.template` on the new row
  ([`31-templates.md`](31-templates.md)).

`GET …/types` also lists the meta rows `any`, `spaceIndex`, `type` and
`collection`: the universal property group, the space-metadata type, and
the two meta-types whose namespaces hold a definition's own metadata
(`type.layout`, `collection.xkey`). None of them is a type an object
takes: setting one as `any.type` is `400 membership.meta_type`, and a
type picker never offers them. The one row typed `spaceIndex` is the
space's own index object.

### Rendering an object

**The layout and the parts come from the object's one type.** Render that
type's `layout` with that type's parts, ordered by `pos`.

**The property groups come from the type AND from every collection the
object is filed under** — one group per owner, each rendered from that
owner's property definitions, alongside the universal `any` group. A
person filed under Reading list shows the person columns and the
reading-list columns on the same object; rendering only the type's group
is the common mistake, and the collection's columns then disappear from
the UI.

Every object has a type — `POST …/objects` refuses a body without one
and the type is never cleared — so there is a layout to render unless
the type was deleted: the id then names no type (`410 object.deleted`).
`page` is the plain document.

`layout` is opaque to the server — `{"type": "<slug>", "config": {…}}` in
the descriptor shape, your vocabulary. Collections carry none: filing an
object changes its columns, never how it renders.

### Pickers

A **type picker** reads `GET /v1/spaces/:spaceId/types` — hidden types
are out by default, and the meta rows above are skipped. A **collection
picker** reads `GET /v1/spaces/:spaceId/collections`, same rule. The type
picker is single-select and the collection picker is multi-select,
because that is what a row holds.

| action | call |
|---|---|
| set the type (replaces the current one) | `POST …/properties/:objectId/type/:typeId` |
| file under a collection | `POST …/properties/:objectId/collections/:collectionId` |
| unfile | `DELETE …/properties/:objectId/collections/:collectionId` |

All four answer `ModifyResult`. The two POSTs pre-flight the id and refuse
the wrong slot: a collection id in the type route is
`400 type.not_a_type`, a type id in the collection route is
`400 collection.not_a_collection`, an unknown definition is
`404 type.not_found` / `404 collection.not_found`, a deleted one
`410 object.deleted`, and an unknown object
is `404 object.not_found`. Filing is idempotent. Neither `DELETE`
pre-flights anything, deliberately: it is the repair path for a bogus id
already on the row.

Retyping is not a delete. The old type's values stay on the row as orphan
data, read-tolerant, and so do its datasets' records — which its parts no
longer admit writes to. Unfiling likewise leaves that collection's values
in place.

Deleting a collection (`DELETE …/collections/:collectionId`) leaves its
members as they are: each keeps the collection id in `any.collections`
and its values for the collection's columns. The server cannot clean
them up reliably — a device that was offline can file an object under
the collection after the delete. When you show an object's collections
(its property groups, its collection chips, the ticked boxes in a
picker), ignore an id that is not a known collection. Lists are not
affected: nobody lists the members of a collection that no longer
exists. To clean up, unfile the object from the dead id with the
`DELETE` above; any client may, none has to.

### Creating a type vs a collection

**A type is a format; a collection is a set of columns.** Create a
**type** only when the thing needs a layout or a part of its own —
Profile, Task, Meeting. "It needs different properties" is never the
reason: that is a **collection**, and the objects filed under it keep
the type they have — People and Organisations are collections of
profiles; Deals, Projects and a Reading list are collections of pages.
The catalog holds itself to this: a catalog type that declares neither a
layout nor a part does not validate.

A collection names the type of its rows in **`meta.defaultType`** — the
xKey of a type, resolved against the space's type list like a relation
target. Create an object INSIDE a collection with that type and the
collection in `collections`; when the key is absent, or names a handle
no type in the space carries, use `page`. The server does not enforce
it — filing any object under any collection stays legal — and a user
collection sets its own through `PATCH …/collections/:collectionId`.

    POST /v1/spaces/:spaceId/types
      {name?, description?, iconCid?, xKey, layout?, hidden?, meta?}
      → 201 {"typeId": "…"}

    POST /v1/spaces/:spaceId/collections
      {name?, description?, iconCid?, xKey, parentId?, hidden?, meta?}
      → 201 {"collectionId": "…"}

Both require a non-empty `xKey` (slug the name, with a `_2`, `_3`, …
suffix while the slug is taken; it must survive renames)
— without one it is `400 type.xkey_required`. The handle is unique across
types **and** collections in the space: a collision with an existing
`xKey` or id is `409 type.xkey_conflict`, whose `details` name
`existingTypeId` or `existingCollectionId`; so is a handle the usecase
catalog declares (`details.catalogBundleId`, `details.usecase`). Neither create takes inline
property definitions (`400 request.unknown_field`) — add each column
afterwards through `POST …/types/:typeId/properties` or
`POST …/collections/:collectionId/properties`.

Built-ins are registered, not created here, and a write on one is
`400 type.registered` / `400 collection.registered`.

Mint a definition here only for what a USER creates in their own space. A
type or collection your app depends on goes in the catalog instead
(§ Usecases and the catalog) — that is what makes two clients converge on
one `person` instead of two.

## Properties

A property definition is `{name, description?, xKey, kind, scope?,
xFormat?, meta?}` — the same body, the same patch grammar and the same
ids on a type and on a collection; only the owner segment of the route
differs. `kind` is required and **pinned on first write** — it
is the storage contract (`string`, `array`, `number`, `boolean`,
`datetime`, `object`). `xFormat` is the descriptor: an opaque bag whose
interpreted keys are `type`, `icon`, `pos`, `options`, `relation`,
`config`, `links` ([`27-descriptors.md`](27-descriptors.md)). A reference
property is `kind: array` with `xFormat.type: "relation"` and values
`["any://<objectId>", …]`; a member property is `kind: array` with
`xFormat.type: "member"` and values `["any://u/<identity>", …]` — either
slug is also what puts its values into the backlinks index; a property
with neither slug nor an `xFormat.links` marker indexes no links until
it is patched with `{"set": {"xFormat.type": "relation"}}`.

### Value shapes that bite

[`27-descriptors.md`](27-descriptors.md) governs this table — check it there
before relying on a slug not listed.

| descriptor `type` | kind | value |
|---|---|---|
| `text` / `url` / `email` / `phone` | `string` | a string |
| `date` / `datetime` | `datetime` | `{"$date": "2026-08-05T17:00:00.000Z"}` — `date` must land on midnight UTC |
| `relation` | `array` | `["any://<objectId>"]` — **a bare object id is rejected** |
| `member` | `array` | `["any://u/<identity>"]` — a bare identity or the legacy `any://m/…` form is rejected |
| `choice` | `array` | **always an array** of option **keys**, not names — a single choice is `["qualified"]`; `config.multiple` controls arity, not kind |
| `number` / `currency` / `percent` | `number` | a number |
| `checkbox` | `boolean` | a bool |

`xFormat.relation.targetTypes` holds **xKeys**, not ids — resolve a
catalog xKey through the bundle registry and a user definition's xKey
against the space's type and collection lists before rendering a picker.

Built-in fields render through the same table: `any.name`,
`chat_messages.createdAt`, a dataview's `name` all come back from
discovery (`description` / `x-format` on the field node) and
`GET …/types/:id/properties` (`description` / `xFormat`) with a
description and, where a slug fits, a descriptor. Where none fits
(markdown text bodies, identities, record ids) the `description` says
what the value is — hardcode nothing a descriptor already tells you.

### Editing a definition

`PATCH …/types/:typeId/properties/:propId` — and its
`…/collections/:collectionId/properties/:propId` twin — takes `{set,
unset}` of dotted paths. One endpoint covers rename and the whole option
lifecycle, because options are leaves under
`xFormat.options.<key>.{name,color,pos}`:

    {"set": {"name": "Labels",
             "xFormat.options.vip.name": "VIP",
             "xFormat.options.vip.pos": "a0"}}

`kind`, `scope`, `items` and `properties` are pinned → `400
property.immutable`. `xFormat.type` is **not** pinned — the slug moves within
what `kind` already allows (`text`→`url`, `number`→`currency`), which is what
bounds the damage ([`27-descriptors.md`](27-descriptors.md) § `type` is
mutable). Option delete is a hard `$unset` and is dangling-tolerant: values
keep the orphan key, so renaming an option is one write and zero object
writes.

## Reading data

`POST /v1/spaces/:spaceId/objects/query` for object rows,
`POST /v1/spaces/:spaceId/query` (with `objectId` + `dataset`) for a
dataset's records on one object, and
`POST /v1/spaces/:spaceId/datasets/query` (with `dataset`) for a shared
dataset's records on every object. All take `filter` / `sort` / `limit` /
`offset` / `projection`, and all have a `…/subscribe` twin that streams a
snapshot then live deltas. On a subscribe, `limit` requires `sort` — a live
window has to be ordered. Property paths are `"<ownerId>.<propId>"`,
where the owner is the object's type or one of its collections.

Filter by type with plain equality — `{"any.type": "<typeId>"}`, `$in`
for a set. Filter by collection with membership —
`{"any.collections": "<collectionId>"}` matches any element of the array,
`$nin` excludes, `$all` demands several at once.

### One object, three roles — and what it means for filters

A bundle or app root is a single object, and that one object can be three
things at once:

1. the **sidebar entry** — filed under the `miniapp` collection, with
   `miniapp.bundle` naming the install;
2. a **definition** — a type or a collection. Its row carries the marker
   `__type__` or `__collection__` in `any.type`, and its id is the
   `typeId` / `collectionId` every other object uses;
3. the **host of its own data** — it holds `<rootId>.<propId>` values and
   the records of its own datasets.

All three at once, and with no flag: **a definition hosts itself.** The
contacts root keeps its layouts on itself, the general chat keeps its
messages on itself, a favourites root keeps its entries on itself, and
none of them declares anything to say so — nor is the root a member of
itself.

The marker is what keeps filters simple. It sits in `any.type`, so a
definition row never matches `{"any.type": "<rootId>"}` or
`{"any.collections": "<rootId>"}`: its own id is in neither slot.
**Member queries need no marker exclusion.**

```json
{"$and": [{"any.type": "<typeId>"},
          {"any.collections": {"$nin": ["bin", "template"]}}]}
```

That clause is the one exclusion an ordinary list still needs: a binned
object and a template both keep their type and their collections
(§ Content surfaces).

### Timestamps

Record stamps are ext-JSON instants in both directions:
`{"$date": "…Z"}` (writes also accept `{"$date": <millis>}`). Filter
literals must be wrapped the same way — a bare number or ISO string does
not error, it silently matches nothing, because comparisons are bracketed
by type. `createdAt` / `modifiedAt` / `modifiedBy` on the object row are
server-derived; sort recency with `{"sort": ["-modifiedAt", "-id"]}`.

The mapped convenience structs are the exception: `SpaceInfo.createdAt`
is an RFC3339 string and `HistoryChange.timestamp` is unix seconds. Both
are display-only.

Query grammar and index guidance: [`09-query.md`](09-query.md).

## Writing data

**Object create** takes exactly four keys (`from` copies an object,
[`31-templates.md`](31-templates.md)) — any other top-level key is
`400 request.unknown_field`, and a wrong shape (`type` or `from` not a
string, `collections` not an array, `initialProperties` not an object) is
`400 request.schema`:

```json
{ "type": "<typeId>",
  "collections": ["<collectionId>"],
  "initialProperties": { "any": {"name": "Ada Lovelace"},
                         "<typeId>": {"<propId>": "ada@example.com"},
                         "<collectionId>": {"<propId>": "a0"} } }
```

`initialProperties` is keyed by **any owner the object will have** — its
type or any of its collections.

Later property writes go through
`POST …/properties/:objectId/set/:ownerId`; arbitrary record writes
through `POST /v1/spaces/:spaceId/modify`; idempotent batch ingest into an
`idRule: user` dataset through `POST /v1/spaces/:spaceId/upsert`.

**No property write creates its own owner.** A value under `<ownerId>` is
admitted only while the object has that type or that collection, and a
dataset lives on an object only while its type declares the part that
owns it; a write without either is `400 dataset.not_declared`. Set the
type and file the collections deliberately — at create via `type` /
`collections`, or through the routes in § Pickers.

Record writes (modify, property set, the chat and block endpoints) return
`{versionId, changeId, recordIds}`, not the body — read it back through
query. Upsert returns `{pages: [{versionId, changeId, recordIds}],
created, updated, skipped, rejections?}`. Object and definition creation
answer with the new id under a per-kind key (`objectId`, `typeId`,
`collectionId`).

## Content surfaces

| surface | how |
|---|---|
| **Document** | set a type with an editor part — `page` is the built-in one. Blocks: `…/objects/:o/editor/:collection/blocks`; whole body: `GET/PUT/PATCH …/editor/:collection/markdown`. Read with `dataset` set to **the same `:collection`** — the storage collection — sorted `["nav.pos", "id"]` and read whole: `editor_blocks` for the canonical body `page` uses, `<typeId>_<key>` for an editor dataset a type declares under a key of its own. |
| **Chat** | set a type with a chat part — any user type may declare `{"module": "chat"}`, next to an editor part or alone, and each of its objects is a conversation. The space-wide one is the `general-chat` usecase; its root is filed under `miniapp`, so it sits in the sidebar with the other apps. Writes: `…/objects/:chat/chat/messages`. Read via `dataset=chat_messages` sorted `["-_ver.id", "-id"]`. |
| **Wiki tree** | the `wiki` collection's three properties on the objects filed under it: `parentId` (`""` = top level), `pos` (lexid), `folder`. Children = objects query filtered on the parent property, the collection and the shared `$nin` clause, sorted on the pos property, then `id`, plus the `library-rows` records merged in by the same two values ([`28-well-known-bundles.md`](28-well-known-bundles.md) § Library rows). The server allocates no positions. |
| **Saved views** | one `dataview` object per host, holding `dataviews` (tables on the host) and `views` (views of a table). |
| **Favourites** | the client-registered `favorites/v1` bundle on the tech space. |
| **Bin** | file the object under the `bin` collection, unfile to restore. |
| **Templates** | an object of the target type filed under `template`; `POST …/objects` with `from` copies it ([`31-templates.md`](31-templates.md)). |
| **Links panel** | what links here and what this links to: `GET …/objects/:o/backlinks` (`{object, parts}`), `GET …/objects/:o/links`, account-wide `GET /v1/backlinks?target=`; refresh on the device bus event `links.updated`. Edges come from editor blocks, chat messages and every property or field whose descriptor carries a link marker (`relation` / `markdown` slug, or `xFormat.links`). Recipe: [`08-clients.md`](08-clients.md) § 15; wire shape: [`03-api.md`](03-api.md) § Links and backlinks. |

The markdown bridge round-trips exactly: re-PUTting what GET returned
writes nothing. Import normalises (a tight list becomes one record per
item), so diff against a GET, never against your source text.

### The general chat is derived

`POST /v1/catalog/general-chat/setup` returns the space's well-known
chat: a derived root, so both sides of a 1-1 compute the same id offline
and no install can fork, and a permanent one. Every other chat is an
ordinary object of a type with a chat part — created, listed and
deleted like any object, with no convergence beyond its type's.

## Error and shape conventions

- Every non-2xx is `{"error": {"code", "message", "details?"}}`.
  Unknown body fields are rejected and the message names the accepted
  set — read it, it is usually the whole fix. Unknown **query**
  parameters are ignored.
- Create replies use a per-kind key (`objectId`, `typeId`,
  `collectionId`, `propId`, `partId`, `fileId`); list replies use `id`.
- File **attach** and the payload-row query are object-scoped
  (`/v1/spaces/:s/objects/:o/files[/query]`); every other file read,
  download, status and delete is space-scoped
  (`/v1/spaces/:s/files/:fileId/...`).
- A derived object (any bundle root installed with `derived: true`, such
  as the general chat) is permanent: `DELETE …/objects/:id` answers
  `409 object.derived_undeletable`.
- A saved view's stored `query` carries a `type` discriminator. Send
  `query.filter` and `query.sort` to the query endpoints, never `query`
  itself.

Codes: [`06-errors.md`](06-errors.md). Endpoint catalogue:
[`03-api.md`](03-api.md). Call patterns and paging:
[`08-clients.md`](08-clients.md).
