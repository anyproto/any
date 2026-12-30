# Well-known bundles — the usecase catalog (client contract)

The server ships a catalog of well-known bundles, grouped into
**usecases** a client sets up in a space with one call, dependencies
included. Every client, device and member that sets a usecase up lands
on the same types and collections with the same ids. The catalog is a
yaml file embedded in the binary (`internal/catalog/catalog.yml`),
read-only over HTTP, validated at build time; the registry mechanics
underneath are the ordinary bundles surface (`03-api.md` § Bundles).
Nothing is set up unless a client asks.

**The catalog is the source of truth for every well-known app, type
and collection.** An app that ships in a client — a sidebar entry, a
built-in surface, an agent's ingest target — declares in its bundle
everything it needs: the miniapp root AND the types, collections,
properties and datasets its content uses. A client never mints a type
or a collection of its own for one of these: two clients (or one
client on two devices, or an agent) minting by xKey race on `409
type.xkey_conflict` and leave a space where one device's entries are
invisible to the other. Resolve the definition from the setup reply or
the registry (§ What a client does with the reply). A client-minted
definition is one a USER creates in their own space; one a shipped app
needs belongs in `internal/catalog/catalog.yml`.

## Model

```
usecase    = { id, name, description?, guide?, requires: [usecase id], bundles: [bundle] }
bundle     = { id: "system:<name>/v<n>", name, description?, derived?, hidden?,
               type?, collection?, miniapp?, parts?, supersedes?: [bundle id] }
type       = { xKey, layout?, properties: [property draft with xKey] }
collection = { xKey, meta?, properties: [property draft with xKey] }
miniapp    = { bundle?, <any other property of the built-in miniapp collection> }
parts      = [ part draft ]                   # the POST …/types/:typeId/parts shape
```

A **usecase** is the unit a client asks for: a set of bundles installed
together plus `requires`, the usecases that must be present first.
Its `description` is one line for a developer; its `guide` is markdown
for an agent (§ Guides).
A **bundle** is one root object registered under a permanent
`system:` id — one registry row, one root, for the space's lifetime.
It declares at least one of `type`, `collection`, `miniapp`, `parts`,
and what the root IS follows from that:

| declares | the root is | objects relate to it by |
|---|---|---|
| `type` | a type object, `typeId = rootId`; `xKey` is its handle | being their one `any.type`; values at `<typeId>.<propId>` |
| `collection` | a collection object, `collectionId = rootId`; `xKey` is its handle | listing it in `any.collections`; values at `<collectionId>.<propId>` |
| `miniapp` | the object a client opens; filed under the built-in `miniapp` collection with `bundle` = the bundle id | opening it; `miniapp.bundle` says what to run |
| `parts` | a type with datasets; the records live on the objects of that type — and on the root itself | having it; records in the storage collection `<typeId>_<key>` |
| `collection` + `miniapp` | one object that is both (the wiki: the app, and the collection its pages are filed under) | both |

**A type is a format.** It brings a layout or a part of its own — what
an object of it looks like, or content it owns. A definition that only
adds properties is a `collection`, and the objects filed under it keep
the type they have. A `type` that declares neither a `layout` nor a
bundle-level `parts` entry is refused as `catalog.bad_field`
(§ Validation). `collection: {xKey}` alone — no properties — is a valid
**marker collection**: what an object is filed under, resolvable by
handle, with no columns.

**A collection names the type of its rows.** `meta` is the definition's
open flag bag (`03-api.md` § Collections), and `meta.defaultType` holds
the xKey of the type an object created INSIDE the collection gets — a
`profile` for a person, absent for a deal, which is a `page`. Clients
read it; the server does not enforce it, and filing an object of any
other type under the collection stays legal. The validator requires it
to name a type of the usecase, its `requires` or a registered type. It
is a handle, resolved
per space like a relation target, and one no type in the space carries
reads as absent.

**A root defines a type or a collection, not both**, and **a
collection declares no parts** — both are refused as
`catalog.bad_field` (§ Validation). A `type` block takes `layout`; a
`collection` block has no layout and no parts, because an object's
layout and parts come from its one type. Property drafts are identical
on the two surfaces.

**A definition hosts itself.** A declaring root holds its own
`<rootId>.<propId>` values and the records of its own datasets with no
flag and no self-membership: the contacts root keeps its `layouts`
records, the general chat's root its messages. The marker sits in
`any.type` — `__type__` on a type object, `__collection__` on a
collection object, never the root's own id — so a definition row
matches neither `{"any.type": "<rootId>"}` nor
`{"any.collections": "<rootId>"}`, and a member query needs no marker
exclusion.

**Created roots, one exception.** Every catalog root is a created
root: deletable (`DELETE …/bundles/<id>` uninstalls it), forking
when two devices of one account install while apart (§ Forks). The
general chat is the one `derived: true` bundle — chat content cannot
be merged across objects (`creator` / `createdAt` come from the change
envelope), and a 1-1 space has no owner to break a tie — so its root
is a function of (space, bundle id): it never forks and can never be
deleted (`409 object.derived_undeletable`). It is the space's
well-known chat, not its only one: any type may declare the chat
module (`16-chat.md` § Finding the chat object for a space).

**Naming.** Usecase ids are slugs (`[a-z][a-z0-9-]*`: `wiki`,
`general-chat`, `contacts`); they never enter a space and need no
encoding in the path. Bundle ids are `system:<name>/v<n>` — the
`system:` prefix makes them the server's (a client ensure under it is
`409 bundle.reserved`), the version is part of the id, and a bundle
that changes shape takes a new id (§ Evolution). Type and collection
xKeys (`[a-z][a-z0-9_]*`) share one namespace — unique across the
catalog, types and collections together, except between a bundle and
one it supersedes (§ Superseding), and disjoint from the registered
type ids and the meta ids `any`, `type` and `collection`; property
xKeys (`[A-Za-z][A-Za-z0-9_]*`) are unique within their definition.
`relation.targetTypes` name definitions by xKey — a type or a
collection — so cross-bundle references need no id resolution.

## Guides

A usecase's `guide` is markdown that teaches an agent the app: enough to
help a person use it and to work with its data. A usecase with a
`miniapp` bundle must have one; any other may omit it. It is at most
4000 characters, because `GET /v1/catalog` carries every guide.

What a guide says:

- what the app is for, and the screens or views it has;
- the main flows: how a person creates, finds, changes, completes or
  files things;
- where the data lives: the type or collection by xKey, the properties
  that carry the meaning, how an item relates to other objects.

How it is written:

- in plain, direct sentences, 100 to 300 words, with no heading deeper
  than `###` and no tables;
- in terms that hold for every client: concepts and flows, never one
  client's layout, gestures or shortcuts;
- without repeating the property list the bundles declare. It explains
  what the properties MEAN in use: what makes a task done, what a
  journal entry is keyed by;
- as facts of the app and its data. A guide does not set policy for an
  agent's conduct: each agent has its own rules for when to act. Advice
  that follows from the data model belongs in it, such as one object per
  contact with several roles.

A change to what an app's data means changes its guide in the same
commit.

## Endpoints

Account-scoped, behind the auth guard, outside the space group
(the catalog belongs to the server, not to a space).

```
GET  /v1/catalog                    → 200 {usecases: [CatalogUsecase]}
GET  /v1/catalog/:usecaseId         → 200 CatalogUsecase            404 catalog.not_found
POST /v1/catalog/:usecaseId/setup   → 200 CatalogSetupResponse
     {spaceId}
```

`CatalogUsecase` is the entry as the catalog declares it:

```jsonc
{ "id": "wiki", "name": "Wiki", "description": "A tree of pages — parent link, sibling order and folder flag",
  "guide": "The Wiki is the space's tree of pages. …",
  "bundles": [ { "id": "system:wiki/v1", "name": "Wiki", "hidden": true,
                 "miniapp": { "bundle": "system:wiki/v1" },
                 "collection": { "xKey": "wiki",
                                 "properties": [ { "xKey": "parentId", "name": "Parent",   "kind": "string",  "meta": { "index": "none" } },
                                                 { "xKey": "pos",      "name": "Position", "kind": "string",  "meta": { "index": "none" } },
                                                 { "xKey": "folder",   "name": "Folder",   "kind": "boolean", "xFormat": { "type": "checkbox" } } ] } } ] }
```

`description`, `guide` and `requires` are present when non-empty;
`type.layout`, `derived`, `hidden` and `parts` when set. Property and
part entries are the `POST …/types/:typeId/properties` / `…/parts`
draft shapes. A `miniapp` map always carries `bundle` = the bundle id,
filled in where the yaml omits it.

`CatalogSetupResponse` lists every bundle the call touched,
dependencies first, the requested usecase's bundles last:

```jsonc
{ "usecase": "contact",
  "bundles": [
    { "usecase": "people", "id": "system:profile/v1",
      "bundle": { "id": "system:profile/v1", "name": "Profile", "rootId": "<rootId>", "roots": ["<rootId>"] },
      "installed": true, "typeId": "<rootId>", "properties": {} },
    { "usecase": "people", "id": "system:person/v2",
      "bundle": { "id": "system:person/v2", "name": "People", "rootId": "<rootId>", "roots": ["<rootId>"] },
      "installed": true, "collectionId": "<rootId>",
      "properties": { "email": "<propId>", "phone": "<propId>", "organization": "<propId>", "…": "…" } },
    { "usecase": "people", "id": "system:organization/v2", "…": "…" },
    { "usecase": "contact", "id": "system:contact/v1",
      "bundle": { "…": "…" }, "installed": true, "collectionId": "<rootId>",
      "properties": { "owner": "<propId>", "status": "<propId>", "…": "…" } } ] }
```

Per bundle: `usecase` (the entry it belongs to — the requested one or
a dependency), `id`, `bundle` (the converged registry row, the
`03-api.md` § Bundles shape), `installed` (this call registered the
root; for the derived chat, two devices can both report `true` for the
one root they share), and when the bundle declares a definition the
root id under the slot it declares — `collectionId` for a
`collection` bundle, `typeId` for a `type` or `parts` one — plus
`properties`, every property of that definition that has an xKey,
mapped to its id (absent when there are none). A `miniapp` bundle
echoes `miniapp`: the value map the catalog declares, `bundle` filled
in.

Errors: `404 catalog.not_found` (`details.usecaseId`);
`400 request.missing_field` without `spaceId`; `405 space.unsupported`
on the tech space; the space errors (`404 space.not_found`, …); and
per bundle the `03-api.md` § Bundles set — `409 bundle.not_ready`,
`403` for a member without write permission on an install path,
`409 type.xkey_conflict` (§ Handles). An error raised by a bundle step
carries `details.usecaseId` (the id asked for), `details.usecase` and
`details.bundleId` (the step that failed) and `details.spaceId`.

CLI: `any catalog list`, `any catalog get <usecaseId>`,
`any catalog setup <usecaseId> <spaceId>` (`01-cli.md` § Catalog).

## Setup

One call does, in order:

1. **Dependency closure.** The usecase's transitive `requires`,
   dependencies first, each once, the requested usecase last;
   `requires` are walked in declaration order, so the order is
   deterministic. Within a usecase, bundles in declaration order —
   minus the ones this space does not walk (§ Superseding), so the same
   usecase answers a different bundle list in a space that has a
   superseded bundle than in one that does not.
2. **One pass of the registry gate** for the whole list — the same
   gate a single ensure runs: a local check that the space's registry
   has reached this device (in a 1-1, the bounded convergence wait).
   The first bundle that needs the verdict pays it, the rest reuse it.
3. **Adopt-or-install per bundle.** A live winner is adopted — a pure
   read, so a reader member gets the ids too; a writer's adopt also
   heals what the root lacks (§ Evolution). Otherwise the server checks
   the handle (§ Handles), creates the root with everything the bundle
   declares — the marker in `any.type` (`__type__` or
   `__collection__`), the `miniapp` collection with its values, the
   parts and properties, name, xKey, layout, hidden — and registers
   it. A declaring root lands as root + up to 3 changes: one `objects`
   change carrying the marker, the root's collections, `any.name`, the
   definition metadata and the seeded `miniapp` values; then, after
   the registry row, one `datasets` change when the bundle declares
   parts and one `properties` change when it declares properties, in
   that order — a peer may briefly see the parts before the property
   definitions. A bundle with no declaration (a bare miniapp) mints
   its root through the ordinary object create plus the name stamp.

Every step is idempotent: a second setup adopts everything
(`installed: false`, same ids). A **failure mid-walk** leaves the
dependencies it installed, names the failing step in
`details.usecase` / `details.bundleId`, and the next call resumes from
the registry's state.

Who may do what: on a space whose registry has not reached this device
— a space it joined or that another device of the account created,
before the index has synced — setup is `409 bundle.not_ready` for
everyone, the owner and the derived chat included; retry once the
space has synced. A space created on this device has its registry from
creation, so its setup never waits, offline either. A device that
holds the index installs against its local view, so two members
setting up while one is apart, or at the same moment, fork and resolve
(§ Forks) — a space set up by its owner before sharing spares joiners
both. In a 1-1, where the index is never seeded, setup waits for the
registry to converge (bounded), and when that expires the derived chat
installs anyway while a created root is refused. A
member without write permission adopts but cannot install (`403` on
the install path). The create-and-register section runs detached from
the request, bounded by shutdown and two minutes for the whole walk,
so a client that disconnects mid-walk cannot leave an orphan root.

Which usecases a space has is read off the space's bundle list — every
bundle of a set-up usecase has a row under its `system:` id
(`GET …/bundles`, which answers only once the space's registry has
reached this device, so absence is definitive) — mapped to usecases
through the catalog. The reply of
a setup is the convenient form of the same information.

## Handles

These routes keep the catalog's handles free: `POST …/types`, `POST
…/collections`, a client `POST …/bundles` install — or adopt, which
fills in a handle the root lacks — and a handle change through `POST
…/properties/<id>/set/type` or `…/set/collection` with `xkey`. Each
refuses an xKey any catalog bundle declares with `409
type.xkey_conflict` (`details.xKey`, `details.catalogBundleId` and
`details.usecase` — the catalog bundle the handle belongs to —
`details.spaceId`), whether
or not the usecase is set up in the space. Only a catalog bundle that
declares the handle installs with it, a rename that keeps a
definition's current handle passes, and only the current winner root
of a declaring bundle renames onto it — a losing root does not. The check runs for a member who may write (a
reader is refused on permission) and never in the tech space, which
has no catalog. A raw `…/modify` or `…/upsert` on the objects dataset
can still write `type.xkey` and is not checked.

The catalog's xKeys are checked against the space **on the install
path only**: before a root is minted, no type and no collection in the
space — hidden or not, user or registered — may hold the bundle's
`xKey` (as its `xKey` or as its id). A hit is `409 type.xkey_conflict`
with `details.xKey`, the holder as `details.existingTypeId` or
`details.existingCollectionId`, and a message naming the rename below
on the holder's surface, raised before
anything is created, so a refused setup leaves nothing behind (the
dependencies before it stand). The check runs only for a member who
may write (a reader's setup adopts or is refused by permission, never
by handle), and a root ever claimed for the same bundle id is never a
conflict — a leftover loser holding the handle is the registry's to
settle — nor is a derived bundle's own root, whose tree can sync
before the registry row that names it. The registered type ids and
the meta ids `any`, `type` and `collection` are refused as catalog
handles at build time, so they
cannot collide at setup.

A definition that holds a catalog handle before the usecase is set up
— a user's own `contact`, synced from a device that admits it —
blocks that usecase in that space. To free the handle, rename it:
`xkey` is an ordinary value in the meta-type's namespace, so `POST
…/properties/<typeId>/set/type` (or
`…/properties/<collectionId>/set/collection`) with `{"patch":
{"xkey": "contact_own"}}` renames it and the next setup proceeds. The
rename checks catalog handles only — uniqueness against the space's
other definitions lives on `POST …/types` and `POST …/collections` —
so the client doing it owns the outcome, including re-homing the
objects that had the old definition.

An adopt heals a missing handle onto an installed root without this
check, so a space can end with two definitions holding one handle.
Catalog definitions resolve through the registry, never by scanning
handles, so this is visible only in `GET …/types?includeHidden=true`
and `GET …/collections?includeHidden=true`.

## What a client does with the reply

1. Read the catalog to offer usecases; read the space's bundles to see
   what is set up.
2. `POST /v1/catalog/<usecase>/setup` once per space per usecase (and
   again after a failure, or after a release that evolved the usecase),
   and keep the reply: per bundle, `typeId` or `collectionId` and the
   xKey → propId map.
3. Create objects with `type: "<typeId>"` and
   `collections: ["<collectionId>", …]`, write values under
   `<ownerId>.<propId>` (the owner being the object's type or one of
   its collections), query with `{"<ownerId>.<propId>": …}`,
   `{"any.type": "<typeId>"}` and `{"any.collections":
   "<collectionId>"}`. Never key by xKey on the wire.
4. Open a miniapp root by reading `miniapp.bundle` on it and running
   what that bundle id means to the client. A declaring root keeps the
   app's own state as records on itself — a namespaced records dataset
   is the storage collection `<rootId>_<key>`, an unkeyed module
   dataset the module's canonical storage collection (`editor_blocks`,
   `chat_messages`); read either off `GET …/types/<rootId>/parts`.
5. **Resolve catalog types and collections through the bundle
   registry** — bundle id → `rootId` — never by scanning the type or
   collection list for the xKey: after a fork two roots hold the same
   xKey until the loser is resolved, and the registry names the
   winner. `relation.targetTypes` are type xKeys: for a catalog xKey
   go through the registry the same way; for a user type's xKey the
   type list is the only source.
6. Watch the space's bundles (`POST …/query[/subscribe]` on the
   `bundles` dataset of `spaceIndexObjectId`) for `losers` and run
   § Forks when one appears.

## Rendering

- An object has one type, so its `layout` is what renders — hidden or
  not. `hidden` keeps a definition out of pickers, nothing else.
- The object's collections contribute columns and nothing more: no
  layout, no parts.
- An app root that is itself the rendered object — the general chat —
  is a definition, so what renders is the layout it declares
  (`{"type": "chat"}`) over the parts it hosts.
- Then the type's parts in `pos` order, each as its `ui` says: a
  `records` part over the storage collection `<typeId>_<key>` on the
  object, an `editor` part a document (`editor_blocks` when its dataset
  names no key — the body `page` has — `<typeId>_<key>` when it names
  one), a `chat` part a chat.
- A type picker lists the catalog's listed types like any user type,
  a collection picker its listed collections, and both hide the roots
  the registry reports as losers.

## Forks

Every catalog root except the chat is a created root, so two devices
of one account that set a usecase up while apart each mint a root —
two `profile` types with one xKey. After sync the registry names one
winner and lists the other in `losers`; objects that had the loser
keep their values under the loser's id. The client that observes a
loser re-homes those objects onto the winner **column by column
through the xKey map**: set the winner as the object's type (`POST
…/properties/:objectId/type/<winnerId>` replaces the loser) or, for a
collection, attach the winner and detach the loser (`POST` / `DELETE
…/properties/:objectId/collections/<id>`); copy each value from
`<loserId>.<propId>` to the winner's property of the same xKey; merge
a records host's records the same way (upsert into the winner's
storage collection); then `POST …/bundles/system%3A<name>%2Fv1/resolve`
with `{loserRootId}`. The server deletes the loser once its tree has
synced and it has been observed as a loser for five minutes
(`409 bundle.loser_not_ready` until then, retried in the background).
The server never merges: only the client knows what the values mean.
The bundle id carries a slash, so the path segment is percent-encoded.

## Evolution

Adopt heals what a root lacks and never patches, so a later release
may, without a new bundle id:

| change in the catalog | lands on existing installs |
|---|---|
| a property added to a type or a collection | at the next setup by a writer: written by handle under its deterministic id; a property definition the root already holds (live, or removed — the tombstone keeps the id) is left alone |
| a part added to a type | at the next setup by a writer: declared with its datasets; a part the root holds under its key, one the space removed, and one whose dataset the root declares under another part are left as the space has them |
| an `xKey` on a root that has none | at the next setup by a writer: filled in, never changed |
| a `miniapp` value added | at the next setup by a writer: written where absent, never overwritten; the root is filed under the built-in `miniapp` collection first when it is not already |
| a `meta` key added to a collection | at the next setup by a writer: written where absent, never overwritten — a value the space set, `meta.defaultType` included, is the space's own, a cleared one included (PATCH keeps it as `""`). The install itself carries no meta, so the same write runs right after a fresh install |
| an option key added to a `choice` property | at the next setup by a writer: the key is written with all of its catalog leaves (`name`, `color`, `pos`, and each `meta.<k>` separately); a key the definition already carries is left exactly as the space has it — renamed, recoloured, reordered or not |
| a bundle added to a usecase, a usecase added to `requires` | at the next setup: installed like any other step |

A failed `miniapp` value, `meta` key or option-key heal (a permission
or sync race) is not an error: the setup still answers 200 and the next
setup retries it.

Everything else on an existing install — an option's leaves once
present, other `xFormat` edits, display `name`, `layout` and
`hidden` — is the space's to change after install (client `PATCH`
calls on the space's copy); the catalog never patches or removes what
a root carries. The additive rule has one edge: an option key the
space deleted is absent, so the next setup writes it again — remove a
catalog option by shipping a catalog without it and leaving the space's
copy alone, not by deleting it in the space.

What needs a **new bundle id** (`/v2`, a new root; the old install
stays and the client migrates content): changing or removing a part,
or adding a dataset to one the root carries, changing a property's
`kind` or `scope`
(pinned), renaming a type, collection or property xKey (the property
id derives from it), turning a `type` declaration into a `collection`
one or back (the root's marker is written once, at install), changing
`derived`. When the new bundle keeps the old one's xKey — the usual
case, since relations name it — the two cannot share a space, and
`supersedes` is what keeps them apart (§ Superseding).

## Superseding

A bundle that takes another's place lists it in `supersedes`, and the
two are never in one space together. The listing marks the old one
`superseded: true`. What a space receives follows from what it has:

| the space | receives |
|---|---|
| has any bundle of the old set installed | the old set — each adopted and healed like any install, a deleted one minted again — and **not** the bundles that supersede it |
| has none | the bundles that supersede it, and **not** the old ones, which never reach a space on the new shape |

So a space keeps the shape it was set up with for its lifetime, and
only a space set up after the catalog changed receives the new one.
Nothing migrates: objects in the first kind of space keep their type
and their values where they are.

The `supersedes` edges of a usecase form **groups**, one per connected
set: a type that splits into a format and a collection is superseded
by both, and a format that replaces two types supersedes both, so
`profile/v1`, `person/v2`, `organization/v2` and the two types they
stand in for are one group. A group is decided as a whole. A space
that still has `organization/v1` is on the old shape for `person` too,
and uninstalling one old bundle brings that bundle back on the next
setup rather than half of the new set; only a space with none of the
old set left moves to the new one. A superseded bundle may share its
xKey with a bundle that supersedes it, which is the point: every
`relation.targetTypes` naming the handle stays valid in both kinds of
space, resolving to the type in one and to the collection in the
other. It is one step only: a superseded bundle supersedes nothing.

"Has none" is only true of a registry that has reached this device. A
device reading an empty stand-in would install the new set next to the
bundle it stands in for, and the two share a handle. So when a group
has neither an old nor a new bundle present locally, setup runs the
registry gate before it decides, and answers as the install gate
does: the retryable `409 bundle.not_ready` until the space's registry
has arrived. A group settled either way checks nothing.

A client reads which shape a space has from the reply, or from the
registry: the bundle id it finds installed, and whether that bundle
answers `typeId` or `collectionId`.

Uninstall is `DELETE …/bundles/<id>` (`03-api.md` § Bundles): it
deletes the losers and the winner once every one of them is on this
device, the id then reads as not installed, and a later setup mints a
fresh root with nothing of the old install to merge back — for a
superseded bundle only while the space stays on the old shape; once
the last bundle of a group's old set is gone, the next setup installs
the new set instead. Deleting the winner object alone leaves its live
losers claimed for the next setup to inherit; the bundle route on that
row still sweeps them. There is no usecase-level uninstall and no reference
counting — a dependency stays until its root is deleted, and deleting a
definition other objects use leaves their values orphaned (readable, no
schema).

## Shipped usecases

| usecase | requires | bundle | declares |
|---|---|---|---|
| `wiki` | — | `system:wiki/v1` | collection `wiki` (hidden; `parentId`, `pos` — both kept out of the search index — and `folder`, a checkbox) + miniapp |
| `library-rows` | `wiki` | `system:library-rows/v1` | hidden, no miniapp; records part `rows` hosted by the root (`idRule: user`, the id is the Library page: `recent`, `types`, `collections`; `parentId`, `pos`, `removed`) — Library pages placed in the wiki tree (§ Library rows) |
| `collections` | — | `system:collections/v1` | miniapp only, a `page` root — a feature switch: installing it turns on working with types in clients; it declares none of its own |
| `journal` | — | `system:journal/v2` | collection `journal` (hidden; one `date`, a `date`-slug datetime) + miniapp — an entry is a `page` filed under it, one per day; supersedes `system:journal/v1` |
| | | `system:journal/v1` | superseded: type `journal` with the same `date` + editor `body` part + miniapp |
| `meetings` | — | `system:meeting/v1` | type `meeting` (layout `page`; date, duration, participants, labels, words, source) with three surfaces — `notes` (the canonical editor body), `summary` (a second, namespaced editor) and `transcript` (records, `idRule: user`, author-mutable and author-deletable, `skipHistory`, dynamic, search `text` under scope `meetings`) |
| | | `system:meetings/v1` | miniapp only, a `page` root — the sidebar entry that opens the meetings list |
| `tasks` | — | `system:task/v1` | type `task` (layout `task`; `notes`, `parent` → `project` / `area`, `planning` — a `choice` of inbox / anytime / someday, `planned` and `deadline` — `date` days, `completed`, `completedAt`, `position` — a rank kept out of the index) + editor `body` part — the task's page — + chat `discussion` part |
| | | `system:project/v2` | collection `project` (`notes`, `parent` → `area`, `completed`, `completedAt`, `position`) — a project is a `page` filed under it; supersedes `system:project/v1` |
| | | `system:area/v2` | collection `area` (`notes`) — an area is a `page` filed under it; supersedes `system:area/v1`. A task, a project and an area are all listed: ordinary objects the planner creates and a table may show |
| | | `system:project/v1` | superseded: type `project` with the same properties |
| | | `system:area/v1` | superseded: type `area`, no properties |
| | | `system:tasks/v1` | miniapp only, a `page` root — the sidebar entry that opens the planner |
| `bookmarks` | — | `system:bookmark-folder/v1` | collection `bookmark_folder` (`meta.defaultType: page`; `parent` → `bookmark_folder`, single, and `position`) — a folder is a `page` filed under it and sits inside at most one other folder |
| | | `system:bookmark/v1` | type `bookmark` (layout `bookmark`; `url`, `folder` → `bookmark_folder`, single, `archived`, `position`) + editor `body` part for the reader's notes + chat `discussion` part — a bookmark is listed like a task; starring is the [native favorites](25-favorites.md) |
| | | `system:bookmarks/v1` | miniapp only, a `page` root — the sidebar entry that opens Bookmarks |
| `general-chat` | — | `system:general-chat/v1` | derived, hidden; type `general_chat` with `layout {type: chat}` and one `chat` part hosted by the root itself, + miniapp, so the chat is a sidebar entry |
| `overview` | — | `system:overview/v1` | hidden, no miniapp; records part `entries` hosted by the root (`idRule: user`, `dynamic`, `deleteBy: none`) — the space's shared Overview, one record per entry (§ The Overview) |
| `people` | — | `system:profile/v1` | type `profile` (layout `profile`, no properties) + editor `body` part — the one format a person and an organisation share; supersedes `system:person/v1` and `system:organization/v1` |
| | | `system:person/v2` | collection `person` (`meta.defaultType: profile`; email, phone, organization → `organization`, job_title, location, linkedin, birthday, tags); supersedes `system:person/v1` |
| | | `system:organization/v2` | collection `organization` (`meta.defaultType: profile`; kind, domain, categories, location, size, linkedin, main_contact → `person`); supersedes `system:organization/v1` |
| | | `system:person/v1` | superseded: type `person` (layout `profile`) with the same properties + editor `body` part |
| | | `system:organization/v1` | superseded: type `organization` (layout `profile`) with the same properties + editor `body` part |
| `contact` | `people` | `system:contact/v1` | collection `contact` (`meta.defaultType: profile`, as on every role below; owner → `person`, status, source, referred_by → `person`, last_contact, next_follow_up) — the relationship facet a person or organisation is filed under |
| `investor` | `people` | `system:investor/v1` | collection `investor` (investor_type, investor_status, focus, stages, check_size, portfolio → `organization`) |
| `customer` | `people` | `system:customer/v1` | collection `customer` (account_status, plan, annual_value, customer_since, renewal_date) |
| `partner` | `people` | `system:partner/v1` | collection `partner` (partnership_type, partner_status, since, review_date) |
| `vendor` | `people` | `system:vendor/v1` | collection `vendor` (services, vendor_status, contract_value, renewal_date) |
| `cofounder` | `people` | `system:cofounder/v1` | collection `cofounder` (founded → `organization`, since, responsibilities, equity) |
| `candidate` | `people` | `system:candidate/v1` | collection `candidate` (role, candidate_stage, next_interview, resume) |
| `contacts` | `people`, `contact` | `system:contacts/v1` | miniapp, hidden; records part `layouts` (dataset `layouts`, `idRule: user` — the id is an identity collection's xKey, `person` or `organization`; field `blocks`, array) — a definition hosts itself, so the layouts live on the app root with no flag |
| `crm` | `contacts` | `system:deal/v2` | collection `deal` (stage, owner → `person`, organization → `organization`, amount, close_date) — a deal is a `page` filed under it; supersedes `system:deal/v1` |
| | | `system:deal/v1` | superseded: type `deal` (layout `profile`) with the same properties + editor `body` part |
| | | `system:crm/v1` | miniapp only, a `page` root |

Nineteen usecases, thirty-four bundles, six of them superseded. What a
space set up today receives is five types — `meeting`, `task`,
`bookmark`, `general_chat`, `profile` — and fifteen collections with an
xKey. A
type is there only for a format; everything that is a set of columns is
a collection. An identity is a `profile` filed under `person` or
`organization`, and a relationship is one more collection it is filed
under, so one person can be a customer and an investor at once, each
facet carrying its own columns. The two identities are one usecase because
`person.organization` and `organization.main_contact` reference each
other and the `requires` graph must stay acyclic; the roles are one
usecase each so a role lands only when picked (`crm` does not require
them); `deal` lives in `crm` because only the CRM needs it. `choice`
and `relation` properties are `kind: array` even when single-valued;
an amount is `currency` on `number`. The yaml is the authoritative
declaration.

**The sidebar is the `miniapp` collection.** Every catalog root that
declares `miniapp` is filed under it at birth (`rootCollections`), and
a client pins any other object with
`POST /v1/spaces/:spaceId/properties/:objectId/collections/miniapp`
and unpins it with the `DELETE` on the same path. The sidebar is
`{"any.collections": "miniapp"}`, minus bin members and
`miniapp.hidden`, sorted `["miniapp.pos", "id"]`. Order (`miniapp.pos`, a
client-allocated lexid) and visibility (`miniapp.hidden`) are ordinary
property values —
`POST /v1/spaces/:spaceId/properties/:rootId/set/miniapp` with
`{"patch": {"pos": "a0"}}`. Setup writes neither, and never resets
them: it seeds only what the catalog declares, so a later setup
adopting an existing root leaves the reader's order and hides alone.
App roots other than the general chat are created roots, so the
ordinary permission, convergence and fork rules apply; a client
renders the registry's winner when two offline installs converge
(§ Forks).

**A bookmark is an object of the bookmark type, like a task.** Create
it with `type: "<bookmarkTypeId>"` (the `typeId` setup returns for
`system:bookmark/v1`) and list bookmarks with
`{"any.type": "<bookmarkTypeId>"}`. Its values live under
`<bookmarkTypeId>.<propId>`, and its editor `body` part holds the
reader's notes. Its `folder` relation names at most
one folder; a bookmark with no folder and not archived is in the Inbox,
which clients derive rather than store. A folder is a page filed under
the `bookmark_folder` collection, with an optional `parent` folder and a
`position` among its siblings; bookmarks keep a `position` inside their
folder the same way. The separate `system:bookmarks/v1`
root is a `page` filed under `miniapp` and is not itself a bookmark.

**A wiki page is an ordinary object filed under the wiki
collection.** The wiki root is one object that is both the sidebar
entry (it is filed under `miniapp`) and the collection its pages are
filed under; the placement values live in that collection's namespace:

```
POST /v1/spaces/:spaceId/objects
{
  "type": "page",
  "collections": ["<wikiCollectionId>"],
  "initialProperties": {
    "<wikiCollectionId>": { "<parentIdPropId>": "", "<posPropId>": "a0", "<folderPropId>": false }
  }
}
```

`page` is the client's choice — any type works, and a folder is the
same create with `<folderPropId>` `true` and no `type`. Children of a
node, in order, are
`{"<wikiCollectionId>.<parentIdPropId>": "<parentObjectId>"}` sorted
`["<wikiCollectionId>.<posPropId>", "id"]`; the tree is
`{"any.collections": "<wikiCollectionId>"}`, which the wiki root — the
definition — does not match itself. A move is one property write under
the same owner (`03-api.md` § The wiki tree).

**Library rows.** The Library is a client's set of pages over the whole
space, and three of them can sit in the tree as rows of their own:
`recent` (the space's objects by when they were last edited or
viewed), `types` (the page of every type) and `collections` (the page
of every collection). A row is a record, never an object: it has no
id in the space, no body, no name of its own and no children, cannot
be favourited, linked or filed under, and never reaches a page list,
a picker or `/search`. The records live in the `rows` dataset of
`system:library-rows/v1` (storage collection `<rootId>_rows`, read off
`GET …/types/<rootId>/parts`), keyed by the page, so each page is in
the tree at most once:

```
POST /v1/spaces/:spaceId/upsert
{ "objectId": "<rootId>", "dataset": "<rootId>_rows",
  "records": [ { "id": "recent", "fields": { "parentId": "", "pos": "a3", "removed": false } } ] }
```

| field | kind | value |
|---|---|---|
| `parentId` | string | `""` = the top level, else a wiki folder's object id; absent = `""` |
| `pos` | string | lexid in the wiki's `pos` order among the siblings at that parent; absent = after every sibling that has one |
| `removed` | boolean | `true` = out of the tree; absent = in it |

The tree is the wiki objects query plus one
`POST …/query/subscribe` on the root and `<rootId>_rows`, merged by
`parentId` and `pos`; a row sorts among the pages of its parent, equal
positions page first, then by record id. A row whose `parentId` names
no folder of the tree — a page, an object outside the wiki, or one in
the bin — renders at the top level; a subscription on the rows' `parentId`s,
`{"id": {"$in": [<parentIds>]}}` with the folder property and the
membership clause, tells which do. A row is drawn whether or
not the client has the page it names; a client draws the Library's
own name for it. The creating client sets the usecase up with the
wiki, so every joiner adopts one root; a writer in a space without it
runs `POST /v1/catalog/library-rows/setup` when it adds the first
row, and two writers doing so apart fork and merge (below). A row
goes back with `removed: false`. Every
member watches the registry (`GET …/bundles/system%3Alibrary-rows%2Fv1`,
`409 bundle.not_ready` until the registry has reached this device)
and subscribes to the winner's `<rootId>_rows` once its tree has
arrived; no bundle means no rows. Two writers that set it up while
apart mint two roots: the client that observes the loser upserts each
of the loser's rows that is not `removed` into the winner where the
winner holds no record of that id at all, then resolves it (§ Forks).
The dataset is `deleteBy: none`: `delete-records` answers
`409 dataset.undeletable`.

**Journal** is one dated page per day: an entry's type is `journal`,
with a `date` value (a `date` slug on `kind: datetime` — midnight
UTC, `{"$date": …}`), and the type's `body` part is on the editor's
canonical storage collection, so the entry has the same document a page has. The
type is hidden: the app creates entries, nothing picks the type from a
picker.

The catalog converges the TYPE, not the entries: an entry is an
ordinary object create, so two devices opening the same day while
apart write two pages for it. The rule clients share is **lowest id
wins per day** — read a day with `{"any.type": "<typeId>",
"<typeId>.<datePropId>": {"$date": "<day>T00:00:00.000Z"}}`, render
the lowest id, and leave the loser reachable rather than deleting
somebody's writing.

**A meeting is one object.** The `meeting` type says what it IS — when
it started, how long it ran, who took part, how it is classified — and
its three parts are the surfaces a client renders:

- **notes**, the editable document, on the editor's canonical storage
  collection, so a meeting's body is the same body a page has
  (`…/editor/editor_blocks/**` on the meeting object);
- **summary**, a SECOND editor with a storage collection of its own
  (`<typeId>_summary`), because the condensed takeaways are a separate
  document from the notes somebody types during the call;
- **transcript**, one record per spoken turn (`startedAt`, `speaker`,
  `text`), read sorted `["startedAt", "id"]`.

An ingest agent creates the object and writes all three; a reader
renders them and edits only the notes. `idRule: user` makes a
transcript record's id the provider's segment id, so re-ingesting a
turn is an upsert rather than a duplicate. Before writing an ingest:

- `dynamic` leaves a free keyspace beside the declared fields so the
  agent can carry a field the catalog does not declare — and an
  undeclared key has no author rule, so any writer of the space may
  set it.
- A deleted record's id is **burned** (`03-api.md` § Upsert records):
  deleting a turn and re-ingesting the same segment id answers `200`
  with an `upsert.record_deleted` rejection and writes nothing. An
  ingest reads `rejections`, never the status code alone.

Nothing is required — ingest is garbage-tolerant and readers render
placeholders — and every declared value field is `mutableBy: author`,
so the agent revises what it wrote while no other member may touch
those keys. Times are instants (`{"$date": …}`) like every other
timestamp, so date filters and the aggregation date operators work on
them. `participants` and `labels` are `choice`, so their values are
option KEYS: an ingest writes the key (minting the option on the
definition where it needs a new one), and a reader prints
`xFormat.options.<key>.name`, falling back to the key.

### The Overview

A space's Overview belongs to the space: its widgets and sections,
their order, what it opens with and where the space opens to. Writers
change it; every member, readers included, sees the result. It is
one records dataset, `entries`, on the root of `system:overview/v1`;
the storage collection is `<rootId>_entries`, read off
`GET …/types/<rootId>/parts`.

**Set up with the space.** The creating client runs
`POST /v1/catalog/overview/setup` next to the wiki and the chat, so
every joiner adopts the one root. A space without it has no Overview
until a writer changes one: that client runs the setup then and
writes, and two writers doing so while one is apart, or at the same
moment, fork and merge (below). A reader never runs the setup (while
the bundle is absent it answers `403`, or `409 bundle.not_ready`
while its index has never arrived). It reads
the registry instead, and no bundle means the client's defaults. A
reader's write is `403 space.read_only`, like any write in a space it
cannot write. `DELETE …/bundles/<id>` uninstalls the Overview: the
space is back at the defaults, and the next setup mints an empty one
that inherits nothing.

**Forks.** Two writers that set it up while apart mint two roots; the
registry names a winner and lists the other in `losers`. The
Overview's own merge replaces the generic one (§ Forks): once both
trees have arrived — `<L>_entries` answers records, not
`404 object.not_found` — the client upserts each record of the loser's
`entries` into the winner where the winner holds no record of that id
at all, `removed` values included, and leaves every id the winner
holds as the winner has it; then
`POST …/bundles/system%3Aoverview%2Fv1/resolve`.

**The record id says what an entry is**, and no field repeats it:

| id | entry |
|---|---|
| `settings` | the space's Overview settings |
| `w:<source>` | a widget with no target: `w:chat`, `w:tasks`, `w:wiki`, `w:recent` |
| `w:<source>:<id>` | a widget on a definition or an object: `w:type:<typeId>`, `w:collection:<collectionId>`, `w:object:<objectId>` |
| `s:<section>` | a section: `s:recent`, `s:collections`, `s:types`, `s:bin` |
| `f:<token>` | a folder of collections; the token is client-minted |
| `t:<collectionId>` | a collection's place in the manual order and in folders |

The dataset admits `settings`, `f:` with a `[A-Za-z0-9_-]{1,64}`
token, and ids with any other lowercase one-letter prefix followed by
`[A-Za-z0-9._:-]` (`x:…`), up to 256 bytes. A
client skips an id whose prefix or source it does not know. Two
writers adding the same widget write one record, merged per field;
that holds because every field is `mutableBy: any` and the dataset
declares no stamp or author gate.

Fields, every one `mutableBy: any`, none required; an absent record or
field takes the default below:

| field | kind | on | value |
|---|---|---|---|
| `pos` | string | widget, section, folder, collection | lexid; widgets and sections share one order, folders and collections another; equal positions sort by record id |
| `removed` | boolean | widget, section, folder, collection | `true` = off the Overview, or out of the tree; absent = the entry's default: shown, except `s:types` |
| `layout` | string | widget | `link` \| `tree` \| `list` \| `compact` \| `messages` \| `attachments` |
| `view` | string | widget | the saved view shown (for `w:tasks`, the list); absent = the source's first view |
| `limit` | number | widget, section | rows shown before "See more" |
| `attachments` | string | widget with `layout: attachments` | `all` \| `objects` \| `media` \| `files` \| `links`; absent = `all` |
| `counts` | boolean | section | show the numbers beside rows |
| `sort` | string | `s:collections` | `name` \| `manual` \| `recent` \| `count` |
| `name` | string | folder | the folder's name |
| `parentId` | string | folder, collection | the `f:<token>` it sits in; `""` = top level |
| `opensWith` | string | settings | the object opened beside the Overview; absent = the space's chat, or in a space with no chat the most recently modified named object of the `page` type, never an app's root |
| `opensTo` | string | settings | `last` \| `overview` \| `app:<bundleId>`, a catalog app \| `object:<objectId>`, any other object; absent = `overview`; `overview` reads as `last` while `overviewHidden` is `true` or in a client that shows no Overview |
| `editRowHidden` | boolean | settings | the "Edit sections" row is off the Overview |
| `addWidgetRowHidden` | boolean | settings | the "Add widget" row is off the Overview |
| `overviewHidden` | boolean | settings | the space shows no Overview |

Every client applies the same defaults, so one space looks the same
in every app:

| absent | default |
|---|---|
| every widget record | no widgets |
| a section record | `s:recent`, `s:collections` and `s:bin` shown, `s:types` not; at the section's default `pos` below |
| `layout` | `tree` on `w:wiki` and `w:object:` widgets, `messages` on `w:chat`, `list` on the rest |
| `limit` | 10 on `s:recent`, 20 on `s:types` and `s:collections`, 6 on a widget; none on `s:bin`, one row |
| `counts` | off on `s:recent`, on on `s:types` and `s:collections`; none on `s:bin` |
| `sort` | `name` |
| `parentId` | `""`, the top level |
| `editRowHidden`, `addWidgetRowHidden`, `overviewHidden` | `false` |

Every entry has a position. A section with no record or no `pos` sits
at its default, the editor allocator's `Middle()` and the three steps
after it (`03-api.md` § The wiki tree): `s:recent` `PPPP`,
`s:collections` `PPQY`, `s:types` `PPRc`, `s:bin` `PPSl`. A widget or
folder is written with a `pos` (a new widget before `PPPP` unless
placed elsewhere), and one found without one sorts after every entry
that has one, by record id. Every client derives the same values, so
a move writes `pos` on the moved entry only, and two writers moving
different entries apart both keep their move. Under `sort: manual`, a
collection with no `t:` record or no `pos` sorts after the placed
ones, by name. A folder sorts among the collections under the
section's `sort`: by its name, by the count of objects in everything
it holds, by the latest change among what it holds, or by `pos` under
`manual`, an unplaced folder after the placed ones, by name. An entry
whose target is gone — a deleted object, a
resolved loser, a removed definition — is not drawn; its record stays.

The dataset is `dynamic`: a field a newer client writes survives an
older peer. Declaring another field takes a new bundle id (§ Evolution).

**Writes.** `POST …/upsert` with `objectId` = the root and `dataset` =
`<rootId>_entries` diffs field by field; `POST …/modify` `$set`s the
changed paths. A `modify` call is one change: a record id outside the
pattern fails the call whole with `400 dataset.validation` and writes
nothing (`03-api.md` § Modify records); `upsert` answers it per record
in `rejections`. A write that puts an entry on the Overview or in the
tree sets `removed: false`, so a concurrent removal and re-add resolve
last-writer-wins instead of the removal always winning.
Remove with `removed: true`: the dataset is `deleteBy: none`, so
`delete-records` answers `409 dataset.undeletable` and no id is ever
burned.
Return a field to its default with `modify` `$unset`; `upsert` only
sets. A record holds no lists: an array is replaced whole, so two
writers who edit one while apart lose a side.

**The folder tree** is resolved on read, the same way on every
device: a folder cycle from concurrent moves, or a `parentId` naming a
folder that is removed or absent, renders at the top level. Folders
nest two levels deep at most: a folder whose parent itself has a
parent is drawn at the second level, with what it holds.

**Forks of what an entry names.** `w:type:`, `w:collection:` and `t:`
ids name a definition, which may be a forked catalog root. A client
that resolves a loser (§ Forks) moves each entry naming it to the
winner's id: where the winner's id has no entry, an `upsert` with the
loser's fields and `removed: false`; where it has one, nothing. The
loser's entry is `removed: true`. A value naming the loser
(`opensWith`, `opensTo` `object:`) moves the same way.

**Reads.** `POST …/query/subscribe` on the root and
`<rootId>_entries` holds the whole Overview live, for readers too.
Every member keeps watching the registry (the `bundles` dataset on
`spaceIndexObjectId`, or `GET …/bundles/system%3Aoverview%2Fv1`,
`409 bundle.not_ready` until the registry has reached this device)
and subscribes to the winner's `entries` — the winner can change
while two installs converge, and then the subscription moves. Until
the root's tree has arrived, a read of
`<rootId>_entries` answers `404 object.not_found`, and until its part
has, `400 dataset.unknown`: the client shows the defaults and retries
the read when the space's sync status next reports `synced`
(`03-api.md` § Sync status). A writer whose write answers
`400 dataset.unknown` runs the setup again, which fills in a part that
never arrived.

Per-person state — a folded widget, a reader's own view choices —
is not in the Overview: it is the account-private per-space settings
(`03-api.md` § Per-space settings).

## Validation

The catalog is validated as a whole, every problem reported at once
with its yaml path, in three places that run the same code
(`server.ValidateCatalog`): at server boot (any problem refuses to
start, all of them listed), in the test suite (a broken embedded
catalog fails `make test`), and as a **build step** —
`make catalog-validate [FILES="candidate.yml …"]` checks the embedded
catalog and any candidate files, prints one
`<source>: <path>: <code>: <message>` line per problem (`<source>: ok`
for a clean source) and exits 1 on any problem, 2 when a candidate file
cannot be read. CI runs it on every pull request and before every
release build (`18-ci.md` § PR checks), so a broken catalog can neither
merge nor ship. Offline: no server, no space.

Problem codes of the structural layer (`internal/catalog`):

| code | meaning |
|---|---|
| `catalog.bad_yaml` | the source does not parse, or does not decode into the catalog shape |
| `catalog.unknown_field` | a key no catalog struct declares (strict decoding) |
| `catalog.bad_id` | a usecase id that is not a slug, a bundle id off `system:<name>/v<n>`, a type, collection or property xKey or a part key off its grammar |
| `catalog.duplicate` | a usecase id, bundle id, xKey (types and collections share one namespace, except between a bundle and one it supersedes; also when it equals a built-in id), property xKey, part key, dataset key or `requires` entry declared twice |
| `catalog.missing` | a required piece absent — an empty catalog, usecase name or bundles, the `guide` of a usecase with a `miniapp` bundle, bundle name, a declaration (`type` / `collection` / `miniapp` / `parts`), `rootType` on a bundle that declares nothing (every object has a type; `page` for a plain document), property xKey or kind, a dataset key, a relation's `targetTypes` |
| `catalog.bad_field` | a field that contradicts the rest — `type` next to `collection` ("a root defines a type or a collection, not both"), `parts` next to `collection` ("a collection declares no parts"), `hidden` without `type`, `collection` or `parts`, `rootType` next to a declaration or naming an id that is not a registered type, `meta` beyond `index`, `relation.filter`, a wrong module, a `chat` dataset under another key, fields on a module dataset, `deleteBy: author` or a `mutableBy: author` field without a creator stamp, a `search` mapping naming a field the dataset does not declare, a mapping key that is not a string, a node of the wrong shape, and the bounds (name ≤1024 B, guide ≤4000 characters, ≤32 parts, ≤64 properties per declaration); a `type` that declares neither a `layout` nor a part ("a definition that only adds properties is a collection" — a superseded bundle is exempt); a `supersedes` entry naming a bundle that supersedes another (one step only); a collection `meta` key that is not single-level, or a value that is not a string, boolean or number |
| `catalog.unknown_usecase` | a `requires` entry naming no usecase |
| `catalog.cycle` | a self-require, a bundle superseding itself, or a cycle in `requires` — reported as its path (`a → b → a`) |
| `catalog.broken_link` | a `supersedes` entry naming no bundle of the same usecase; a collection `meta.defaultType` naming no type of the usecase, its transitive `requires` or a registered type (a collection's xKey is refused too); a `relation.targetTypes` xKey that is no type or collection of the usecase, its transitive `requires` or a built-in; names the usecase that would have to be required when the definition exists elsewhere in the catalog |
| `catalog.bad_miniapp` | `miniapp.bundle` differing from the bundle id, a key the built-in `miniapp` collection lacks, or a value of the wrong kind |

The server layer adds the descriptor gate and reports its own codes
verbatim at the offending property's or part's path:
`property.format_invalid` (a slug on the wrong kind, a bad option
shape), `request.schema` (a missing or unknown property kind, a bad
scope) and `request.invalid_field` / `request.missing_field` (a
malformed part or dataset draft, a layout that does not encode). The
SDK's own declaration validators do not run here — a draft only the
SDK would refuse surfaces at the first setup. Not checked: whether a
space already holds a type or a collection with a catalog handle (a
runtime `409 type.xkey_conflict` at setup), and the `derived` choice
(a policy, not a syntax).

## See also

- `03-api.md` § Catalog (endpoints), § Bundles (registry, derived
  roots, bundle-declared types and collections, resolve), § Collections
  (the built-in `miniapp`, `bin` and `template`), § The wiki tree
- `27-descriptors.md` (the `xFormat` vocabulary the catalog's
  properties use), `24-data-views.md` (views on a catalog definition: a
  `dataview` on the type or collection object)
- `16-chat.md` § Finding the chat object for a space, `25-favorites.md`
  (a client-registered bundle, for contrast)
- `18-ci.md` § PR checks (`catalog-validate`)
