---
title: CLI
description: Every any command group with its flags — a command that works on the server's data is one HTTP call to it, a few work without HTTP, JSON on stdout.
order: 20
---
# CLI

`any` is one binary in two roles: `any run` starts the server, and every subcommand that works on its data is an HTTP call to it. A few work without HTTP: `any init` and `any debug neural-engine` need no server, and `any stop` signals the server that holds the account's instance lock, failing when none does. The CLI never opens the SDK or any-store, so anything a command does with the server's data you can do from `curl`; not every endpoint has a command.

## Global flags and exit codes

```
--addr <host:port>     # bind address for `run`; connect address otherwise — default: the address
                       # the running server recorded (<account-dir>/server.addr), else 127.0.0.1:2046
--control-token <hex>  # managed server's control token; prefer ANY_CONTROL_TOKEN (a flag is visible in ps)
--api-token <token>    # the token to call with; prefer ANY_TOKEN. Default: the standalone server's own,
                       # read from the data dir
--timeout <duration>   # request timeout, default 30s (does not apply to streams)
--verbose              # log the HTTP request/response to stderr
```

| Exit code | Meaning |
|---|---|
| `0` | success |
| `1` | user error — bad arguments, or a 4xx from the server |
| `2` | server error — a 5xx, or a download, export or stream cut mid-transfer |
| `3` | transport error — the server cannot be reached |

Output is pretty-printed JSON, always. The two deliberate exceptions are `any file download` (raw bytes to stdout) and streaming commands, which print one JSON object per SSE frame — `{"event": "<name>", "data": <payload>}` — so they pipe cleanly into `jq`. When the server is not running the CLI exits 3 and prints `start it with any run in another terminal`; there is no auto-start.

Input conventions: JSON-valued flags (`--pipeline`, `--records`, `--draft`, `--body`, `--x-format`, …) accept `'<json>'`, `@FILE` or `-` for stdin; `--filter` is a Mongo-style filter object; windowed queries take `--projection 'any,<typeId>'` or `'-_ver'`.

## Meta and auth

```
any init [--mnemonic "w1 … w12"] [--mnemonic-stdin] [--index N] [--new]
         [--config PATH] [--data-dir PATH] [--account ID] [--wallet PATH] [--passkey-stdin]
any run  [--config PATH] [--data-dir PATH] [--mode standalone|managed] [--account ID]
         [--addr host:port] [--wallet PATH] [--passkey-stdin]
         [--log-level debug|info|warn|error]
any auth login [--mnemonic …|--mnemonic-stdin|--account ID] [--index N] [--replace]   # POST /v1/auth
any auth pair [--scan] [--device-name NAME] [--replace] [--yes] [--no-qr] [--invert-qr]  # relay-only device pairing (joiner)
any auth logout                                                   # DELETE /v1/auth (managed)
any auth discard                                                  # DELETE /v1/auth/login: cancel a waiting login
any auth status                                                   # GET /v1/auth
any status                                                        # GET /v1/health
any token create <name> [--tied-to-account]                       # POST /v1/tokens: a full-access token for an app
any key create <name> [--app SLUG] [ACCESS]                       # POST /v1/keys: a lasting key for an outside tool
any key list                                                      # GET /v1/keys
any key change <id> <name> ACCESS                                 # PUT /v1/keys/:id: replaces the name and all the access
any key revoke <id>                                               # DELETE /v1/keys/:id
any key requests                                                  # GET /v1/key-requests: the tools that wait for your answer
any key approve <code> [--space ID=read|write[:BUNDLE]]... [--all-spaces read|write] [--yes]   # PUT /v1/key-requests/:id: asks which spaces, then to confirm
any key deny <code>                                               # PUT /v1/key-requests/:id
#   ACCESS: [--space ID=read|write]... [--all-spaces read|write] [--full-access]
any stop [--config PATH] [--data-dir PATH] [--account ID]         # signal the server holding the account lock
any version                                                       # binary version, plus the server's when one runs
```

`--mode managed` starts a host-owned server: it never resolves an account from disk, the phrase arrives over `POST /v1/auth` on every launch, and it prints its control token as the second stdout line (`CONTROL_TOKEN <hex>`). `auth login --replace` (switch in place) and `auth logout` are managed-only and need that token (`ANY_CONTROL_TOKEN`); `account delete`, `account revert-deletion`, `token create` and `key` need it on a managed server. `any stop` sends no HTTP and takes no `--addr`: it finds the server by its held account lock and signals it — so it works against a wedged server and one on an ephemeral port; a standalone server refuses `POST /v1/shutdown`. Not available on Windows (no signal to send — stop the server with Ctrl-C).

`any init` creates the data dir and an account wallet, printing the BIP-39 mnemonic to stderr once; a mnemonic that cannot be written fails it (exit 1) with the wallet already created. With `--mnemonic` / `--mnemonic-stdin` it restores an existing account (same phrase, same account id, a fresh device key) — prefer stdin so the phrase stays out of shell history. `--index` defaults to 1 (the any derivation index; 0 restores an anytype-derived account); `--new` forces an additional account. `any run` never creates wallets: with no resolvable account it starts unauthorized and waits for `any auth login`. See [Accounts](../auth/accounts.html).

`any auth pair` (joiner; displays by default, or scans with `--scan`) and `any devices pair` (holder; scans by default, or displays with `--display`; `--scan` is also accepted) run relay-only device pairing. `--device-name` names the joining device (`auth pair`), `--replace` switches a managed server (`auth pair`), `--yes` skips `[y/N]` prompts, `--no-qr` omits QR art, and `--invert-qr` / `--invert-qr=false` overrides `COLORFGBG`. Scan mode reads the `ANYPAIR1` token from stdin (never as a positional argument); prompts, QR art, sanitized metadata, and `keySent` warnings go to stderr, and input typed ahead answers the upcoming prompt. Stdout prints only the final sanitized snapshot JSON; on a managed server, `any auth pair` refuses up front on Unix when stdout points to `/dev/null` or is closed (`>&-`), and otherwise includes the claimed `accountKey` on stdout (store it securely because `/claim` is one-shot). Signals (`SIGINT`, `SIGTERM`, `SIGHUP`, `SIGQUIT`) cancel an active session before exiting; after a managed `/claim`, `POST /v1/auth` gets a 5 s post-signal grace window and reports an unknown outcome pointing at `GET /v1/auth` if no HTTP reply arrives. See [Device pairing](../auth/pairing.html).

## Account, identities, devices

```
any account                                                             # GET /v1/account
any account set-metadata [--name N] [--description D]                   # PUT /v1/account/metadata
any account set-icon <path> [--name N]                                  # PUT /v1/account/icon (raw image body; - = stdin)
any account icon [-o PATH]                                              # GET /v1/account/icon
any account delete-icon                                                 # DELETE /v1/account/icon
any account redeem <code>                                               # POST /v1/account/access-code
any account limits                                                      # GET /v1/account/limits
any account delete --yes                                                # POST /v1/account/deletion (deletes the account from the network)
any account revert-deletion                                             # DELETE /v1/account/deletion

any identities list | get <identity> | icon <identity> [-o PATH] | subscribe     # alias: any contacts

any devices list                                     # rows + active map + self
any devices register [--name N] [--app slug[=ver]]... [--remove-app slug]...
any devices activate <app> [--peer <peerId>]
any devices remove <peerId> --yes                    # permanent for that peer id
any devices query     [--filter J] [--sort K] [--limit N] [--offset N] [--total] [--projection P]
any devices subscribe [same flags]
any devices pair [--display | --scan] [--yes] [--no-qr] [--invert-qr]                 # relay-only device pairing (holder)
```

`GET /v1/account` has no subcommand — call it with `curl`.

## Spaces

```
any space create   [--name N] [--description D] [--icon-cid CID] [--type T] [--any-space-type S] [--parent <spaceId>]   # --type any.organization: an organization; --any-space-type: what the account uses the space for; --parent: a child of that organization
any space get      <spaceId>
any space update   <spaceId> [--name N] [--description D] [--icon-cid CID]   # unset flag = keep, --name='' = clear
any space settings <spaceId> [--set k=v]... [--set-bool k=true|false]... [--set-num k=N]... [--unset k]...
any space delete   <spaceId> --yes
any space sync     <spaceId>                         # force one head-sync round
any space retry-push <spaceId>                       # ask the coordinator now to accept a refused child space
any space children <spaceId>                         # the child spaces of a parent (its admins and owner)
any space query      [--dataset spaces|profile] [--filter J] [--sort K] [--limit N] [--offset N] [--total] [--projection P]
any space subscribe  [same flags]                    # live space list, one frame per line
any datasets [<spaceId>]                             # dataset schemas (JSON Schema + x-scope)
any search <spaceId> <query> [--scopes basic,chat,props] [--limit N]
           [--mode hybrid|fts|vector|title] [--require T]... [--exclude T]...
           [--max-data N] [--passages N] [--filter J]
```

`any space settings` writes the account-private per-space settings object; push reads `notifyMode` from it: `any space settings $SP --set notifyMode=mentions`. `any search` defaults to `hybrid` and degrades to FTS when the server has no embedder — the reply's `mode` says which ran; `--limit` counts records, `--max-data` bounds each hit's text window (default 512 runes, `-1` = whole chunk), `--passages` adds up to 10 further matching chunks per record, `--filter` keeps hits whose host object matches an objects-query filter (inline JSON, `@FILE` or `-`).

Space create and list have no dedicated subcommand — use `curl` against `POST /v1/spaces` and `GET /v1/spaces`; join with `any join --token T` below.

## One-to-one spaces

```
any one-to-one start    <otherIdentity>              # aliases: any 1-1, any direct
any one-to-one accept   <spaceId>
any one-to-one decline  <spaceId>                    # sticky; a later start un-declines
any one-to-one register <peerIdentity> [--name N] [--description D] [--icon-cid CID]
any one-to-one pending                               # incoming requests
```

## Catalog and bundles

```
any catalog list                                     # GET /v1/catalog
any catalog get   <usecaseId>
any catalog setup <usecaseId> <spaceId>              # adopt-or-install, dependencies first

any bundle ensure  <spaceId> --body '<json>'|@FILE|-
any bundle list    <spaceId>
any bundle get     <spaceId> <bundleId>
any bundle resolve <spaceId> <bundleId> <loserRootId>
any bundle uninstall <spaceId> <bundleId>
any bundle child   <spaceId> <bundleId> --seed SEED --type T [--collection C]...
```

`catalog setup` prints every bundle it touched with its `typeId` or `collectionId` — whichever kind the bundle declares — and its xKey → propId `properties`, so the ids a client writes with come from the reply, never from minting a definition by xKey.

```bash
any catalog setup wiki $SP
```

## Reads and writes

```
any query-subscribe <spaceId> <objectId> --dataset NAME [--filter J] [--sort K] [--limit N] [--offset N] [--total] [--projection P]
any query-subscribe <spaceId> --properties [same flags]      # per-space objects storage collection
any query-subscribe <spaceId> --all-objects --dataset NAME [same flags]   # a shared dataset across its objects
any aggregate <spaceId> <objectId> --dataset NAME --pipeline '<json>'|@FILE|-
any aggregate <spaceId> --properties --pipeline '<json>'|@FILE|-
any aggregate <spaceId> --all-objects --dataset NAME --pipeline '<json>'|@FILE|-
              [--group-limit N] [--accum-limit N] [--memory-limit N] [--explain]
any upsert <spaceId> <objectId> --dataset NAME --records '<json>'|@FILE|- [--page-size N] [--trace-id T]...
any backlinks <spaceId> <objectId> [--record R --dataset D | --prop P] [--kind K]... [--limit N]
any backlinks --target <any://uri> [--kind K]... [--limit N]  # across every indexed space
any links     <spaceId> <objectId> [--record R] [--dataset D] [--prop P] [--kind K]... [--limit N]
```

`query-subscribe` prints the `ready` → `snapshot` → `changes` → `closed` frames as JSON lines; a window (`--limit` above 0) needs `--sort`. `--kind` takes `mention`, `link`, `card`, `embed` or `relation`.

```bash
any query-subscribe $SP $CHAT --dataset chat_messages --sort=-_ver.id,-id --limit 50 \
  | jq 'select(.event=="changes") | .data[]'
```

Snapshot query, modify and delete-records have no subcommand — call `POST /v1/spaces/:id/query`, `/modify`, `/delete-records` directly.

## Editor

```
any editor blocks create <spaceId> <objectId> --type T [--text S] [--style JSON] [--parent ID] [--pos LEXID] [--collection NAME]
any editor blocks patch  <spaceId> <objectId> <blockId> [--set JSON] [--unset PATH]... [--collection NAME]
any editor blocks delete <spaceId> <objectId> <blockId> [--collection NAME]
any editor edit          <spaceId> <objectId> --old TEXT --new TEXT [--all] [--collection NAME]
any editor edit          <spaceId> <objectId> --edits '<json>'|@FILE|- [--collection NAME]
```

`--collection` names the editor collection (default `editor_blocks`; a namespaced `<typeId>_<key>` for a part with its own editor). `editor edit` is `PATCH …/editor/:collection/markdown`: each `oldText` must match the current rendering exactly (whole-line fuzzy fallback for unicode punctuation and trailing whitespace) and, without `--all`, exactly once. The example needs `- [ ] buy milk` in the document; once it applies, running it again answers `markdown.no_match`.

```bash
any editor edit $SP $DOC --old '- [ ] buy milk' --new '- [x] buy milk'
```

## Chat

```
any chat send   <spaceId> <objectId> --text S | --file FILE|-  [--reply-to MSG]
                [--agent-name N] [--agent-debug-link L] [--agent-done=false]
any chat edit   <spaceId> <objectId> <msgId> --text S | --file FILE|-
any chat delete <spaceId> <objectId> <msgId>
any chat react  <spaceId> <objectId> <msgId> <emoji>          # toggle
any chat read           <spaceId> <objectId> <msgId>          # this message and everything before it
any chat read-all       <spaceId> <objectId>
any chat reactions-read <spaceId> <objectId> <msgId>
```

`<objectId>` is any object whose type declares a chat part; for the space's general chat it is the `rootId` that `any catalog setup general-chat <spaceId>` installs or adopts and prints. Text is markdown; `--file -` reads it from stdin. Edit and delete work on your own messages only. Reading is `any query-subscribe … --dataset chat_messages`.

## Objects

```
any object create <spaceId> --type T [--collection C]... [--properties '<json>'|@FILE|-]
any object create <spaceId> --from OBJ [--type T] [--collection C]... [--properties '<json>'|@FILE|-]

any object type set          <spaceId> <objectId> <typeId>
any object collection attach <spaceId> <objectId> <collectionId>
any object collection detach <spaceId> <objectId> <collectionId>
```

`--type` is required unless `--from` names an object to copy (`page` is the plain document) and `object type set` replaces the previous one — there is no unset. `--collection` repeats; attach and detach are idempotent, and detaching is not a delete: that owner's values stay on the row as orphan data. `--properties` seeds values keyed owner → propId → value, the owner being the type or one of the collections.

`set` and `attach` pre-flight the id (`404 type.not_found` / `404 collection.not_found`, `410 object.deleted` for a deleted one, `400 type.not_a_type` / `400 collection.not_a_collection` when it names the other surface); `detach` pre-flights nothing, so it can repair a row that already carries a bogus id.

```bash
any object create $SP --type page --collection $WIKI
any object create $SP --type $PERSON --collection $CONTACT --properties '{"any":{"name":"Ada"}}'
any object collection attach $SP $OBJ bin     # to the bin
any object collection detach $SP $OBJ bin     # restore
```

## Types and properties

```
any type create <spaceId> --name N --xkey K [--description D] [--icon-cid CID]
                [--layout '<json>'] [--hidden] [--meta k=v]...
any type list   <spaceId> [--include-hidden]
any type update <spaceId> <typeId> [--name N] [--description D] [--icon CID]
                [--layout '<json>'|''] [--hidden[=false]] [--meta k=v]...
any type delete <spaceId> <typeId> --yes                         # objects of the type keep its id

any type property list   <spaceId> <typeId>                        # alias: any type prop
any type property add    <spaceId> <typeId> --name N --kind string|number|boolean|array|object|datetime
                         [--xkey K] [--description D] [--scope synced|account|local] [--x-format '<json>'|@FILE|-]
any type property patch  <spaceId> <typeId> <propId> --set '<json>' [--unset PATH]...
any type property remove <spaceId> <typeId> <propId>
any type property option set    <spaceId> <typeId> <propId> <key> [--name N] [--color C] [--pos LEXID]
any type property option delete <spaceId> <typeId> <propId> <key>

any type part list   <spaceId> <typeId>
any type part add    <spaceId> <typeId> --draft '<json>'|@FILE|-
any type part patch  <spaceId> <typeId> <partId> --set '<json>' [--unset PATH]...
any type part remove <spaceId> <typeId> <partId>

any type part dataset list   <spaceId> <typeId>                    # alias: any type part ds
any type part dataset add    <spaceId> <typeId> <partId> --draft '<json>'|@FILE|-
any type part dataset patch  <spaceId> <typeId> <defId> --set '<json>' [--unset PATH]...
any type part dataset remove <spaceId> <typeId> <defId>
any type part dataset field add    <spaceId> <typeId> <defId> --field '<json>'|@FILE|-
any type part dataset field patch  <spaceId> <typeId> <defId> <fieldId> --set '<json>' [--unset PATH]...
any type part dataset field remove <spaceId> <typeId> <defId> <fieldId>
any type part dataset index add    <spaceId> <typeId> <defId> --index '<json>'|@FILE|-   # {"key","fields",["sparse"]}
any type part dataset index remove <spaceId> <typeId> <defId> <indexId>
```

```bash
any type property add $SP $T --name Stage --xkey stage --kind array --x-format '{"type":"choice"}'
any type property patch $SP $T $P --set '{"xFormat.options.high.name":"High","xFormat.options.high.color":"red"}'
any type property option set $SP $T $P high --name High --color red --pos a0    # same write, sugar
```

## Collections

```
any collection list   <spaceId> [--include-hidden]
any collection get    <spaceId> <collectionId>
any collection create <spaceId> --name N --xkey K [--description D] [--icon-cid CID]
                      [--parent PARENT_ID] [--hidden] [--meta k=v]...
any collection update <spaceId> <collectionId> [--name N] [--description D] [--icon CID]
                      [--parent PARENT_ID] [--hidden[=false]] [--meta k=v]...
any collection delete <spaceId> <collectionId> --yes             # members keep its id

any collection property list   <spaceId> <collectionId>            # alias: any collection prop
any collection property add    <spaceId> <collectionId> --name N --kind string|number|boolean|array|object|datetime
                               [--xkey K] [--description D] [--scope synced|account|local] [--x-format '<json>'|@FILE|-]
any collection property patch  <spaceId> <collectionId> <propId> --set '<json>' [--unset PATH]...
any collection property remove <spaceId> <collectionId> <propId>
```

A collection is what an object is filed under; a type is what it is. A collection takes a name, description, icon, `--xkey`, `--parent`, `--hidden`, `--meta` and property definitions — no parts, no layout. The property verbs are the type ones on a collection owner, same flags and same `{set, unset}` patch rules; the choice-option sugar is on the type group only, so patch the descriptor path directly here.

`--xkey` is required on create, unique across the space's types and collections together, and never a handle the usecase catalog declares (`409 type.xkey_conflict`). `collection list` omits hidden collections (the built-in `miniapp` / `bin` / `template`, and any you marked hidden) without `--include-hidden`; `collection get` resolves them always. A registered built-in refuses a metadata write (`400 collection.registered`).

```bash
any collection create $SP --name Clients --xkey client
any collection property add $SP $C --name Company --xkey company --kind string
any collection update $SP $C --hidden=false --meta pinned=true
```

## Files

```
any file attach   <spaceId> <objectId> <path>|-  [--name N] [--mime M] [--variant V --variant-of FILE]
any file list     <spaceId> [--object OBJ] [--limit N]
any file get      <spaceId> <fileId>
any file download <spaceId> <fileId> [-o PATH] [--variant V]     # raw bytes to stdout by default
any file status   <spaceId> <fileId>
any file stats    <spaceId>
any file subscribe <spaceId>
any file pin | retry | offload <spaceId> <fileId>
any file delete   <spaceId> <fileId> --yes
any file query    <spaceId> <objectId> [--filter J] [--sort K] [--limit N] [--offset N] [--total] [--projection P]
any file query-subscribe <spaceId> <objectId> [same flags]
any file cache size | free <bytes> | sweep
```

The attach receipt normally shows `durable: false` — backup is background work; `any file subscribe` shows the `inflight → durable` flip. `offload` exits 1 with `file.not_durable` while the local bytes are the only copy.

## Local store

```
any local meta                                       # pipeline stages and accumulators
any local collections [--scope account|space] [--space ID] [--count]
any local ensure  <name> [--space ID] [--index 'a,-b']... [--unique-index 'k']...
any local drop    <name> --yes [--space ID]
any local insert | upsert <name> --doc '<json>'|@FILE|- [--space ID]
any local update  <name> <id> --modifier '<json>' [--upsert] [--space ID]
any local delete  <name> [<id>...] [--filter J] --yes [--space ID]
any local get     <name> <id> [--space ID]
any local query   <name> [--filter J] [--sort K] [--limit N] [--offset N] [--total] [--projection P] [--space ID]
any local aggregate <name> --pipeline '<json>' [--group-limit N] [--accum-limit N] [--memory-limit N] [--explain] [--space ID]
any local indexes <name> [--ensure 'a,-b']... [--unique-ensure 'k']... [--drop NAME]... [--space ID]
any local export  [--scope account|space] [--space ID] [--names a,b] --out FILE
any local import  FILE                               # - reads stdin
```

Without `--space` a local storage collection is account-scoped; with it, bound to that space. `export` with neither scope nor names takes every local collection. Nothing here syncs.

```bash
any local ensure scratch --index k,-at
any local insert scratch --doc '[{"id":"a","k":1},{"k":2}]'
any local query scratch --filter '{"k":{"$gt":0}}' --sort -k,-id --limit 50 --total
```

With that collection on an authorized server, export and re-import it:

```bash
any local export --scope account --names scratch --out scratch.anyenc.gz &&
any local import scratch.anyenc.gz
```

`--out -` writes the export to stdout; `any local import -` reads stdin. A failed export exits non-zero and leaves an existing `--out` file untouched when its directory is writable. Without `--names`, export takes every collection in the selected scope; `--space ID` implies space scope. The file is a gzip-compressed anyenc stream carrying scope, space id, names, indexes and documents. Another authorized server imports it with `any --addr http://127.0.0.1:7002 local import scratch.anyenc.gz`; a space-scoped collection is readable there even when that server never had the space.

Import ensures indexes and upserts documents; documents whose ids are absent from the file stay. It commits in chunks, so a failed import can leave earlier chunks in place. It copies local collections only — no CRDT data, no file bytes. Responses and failure codes: [HTTP contract](http-api.html#export-and-import-local-collections).

## Members, invites, ACL

```
any members list | me | requests <spaceId>
any members get <spaceId> <identity>
any members subscribe <spaceId>

any invite create | list | revoke-all <spaceId>
any invite get | revoke <spaceId> <recordId>
any invite guest-key <spaceId>                      # public read-only token (owner)
any invite guest-key-revoke <spaceId>               # rotate the read key
any invite pending                                  # direct-add invites awaiting approval
any invite accept | decline <spaceId>

any join --token T [--name N] [--description D] [--icon-cid CID]

any acl accept       <spaceId> --record R [--permission P]          # R from `any members requests`; default writer
any acl decline      <spaceId> --identity X
any acl grant        <spaceId> <identity> <permission>
any acl remove       <spaceId> <identity>...
any acl add          <spaceId> <identity>[,<identity>...] <permission> [--name N] [--description D]
any acl ownership    <spaceId> --new-owner X [--old-owner-perm P]   # default admin
any acl self-remove | cancel-join | stop-sharing <spaceId>

any child members   <childId>                                       # a child space from the parent side
any child remove    <childId> <identity>...                         # parent's admin or owner
any child ownership <childId> --new-owner X [--old-owner-perm P]    # parent's owner or the child's own; P = reader | writer | admin, default admin
any child delete    <childId> --yes                                 # parent's owner or the child's own; for every member
```

Permissions are `none`, `reader`, `guest`, `writer`, `admin`, `owner`. An organization and its child spaces have no `guest` role and no guest key: the commands that name either fail there with `acl.no_guest_role`. `any acl add` adds accounts by identity in one ACL record; each added account sees an `invite_pending` row and resolves it with `any invite accept` / `decline`. An add that names an account with a role in the space fails with `acl.already_member`, and nobody of the batch is added. An add that names one identity twice fails with `request.invalid_field` when no account of the batch has a role in the space, and with `acl.already_member` when one has. `--name` / `--description` apply to a single-identity add only. The `any child` commands take the child's id alone and reach it from outside — see [Child spaces](../collaboration/child-spaces.html) for who the network accepts on each.

## Sync status, events, processes, push, debug

```
any sync-status space     <spaceId>
any sync-status object    <spaceId> <objectId>
any sync-status subscribe [<spaceId> <objectId>]    # account-wide without args

any read-state unread <spaceId> [--cursor C] [--limit N]    # what became unread after a cursor

any events publish --type T [--scope device|account|space] [--space ID] [--target X] [--data J|@FILE|-]
any events subscribe [--scope S]... [--type T|x.*]... [--space ID]... [--target X]...

any process list
any process cancel ID [--identity X]

any push token set --platform ios|android --token TOKEN
any push token revoke | status
any push subscriptions

any debug space  <spaceId>                          # per-peer headsync counters
any debug object <spaceId> <objectId>               # tree + sync snapshot (walks the tree)
any debug p2p                                       # direct-layer snapshot (LAN + global)
any debug neural-engine [--function s128]           # no server: Core ML plan, load and predict times per function (Apple Silicon)
any local-discovery [on|off]                        # mDNS announce+browse switch (works before auth)
```

```bash
any events publish --type ui.open_space --data '{"spaceId":"'$SP'"}'
any events subscribe --type 'ui.*'
```

> **Note.** `GET …/sync-status/peers` has no subcommand and returns `501` until the SDK exposes a stable per-space peer list; `any debug space` is the diagnostic equivalent. The push commands exit 1 with `push.disabled` unless the server has a push node configured.
