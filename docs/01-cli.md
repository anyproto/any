# CLI

## Principles

- **Default mode is client.** `any space get <id>` sends a GET to the
  running server.
- **Running the server is an explicit subcommand.** `any run`.
- **Commands that work on the server's data map 1:1 onto endpoints:**
  one invocation makes one request, and a few, such as `any aggregate`,
  pick the endpoint by their flags. `any key approve` and `any key deny` first
  read what they answer. Not every endpoint has a command; the ones below without one are
  HTTP-only (`03-api.md`). A few commands work without HTTP: `any init`
  and `any debug neural-engine` need no server, and `any stop` signals
  the server that holds the account's instance lock, failing when none
  does.
- **Output is JSON.** Pretty-printed (easier for both humans and piping
  through `jq`); streams print one JSON object per frame. No table
  rendering.
- **Exit codes**: 0 success, 1 user / 4xx error, 2 server / 5xx error
  or a download, export or stream cut mid-transfer, 3 can't reach
  server.

## Command surface

### Meta

```
any init [--mnemonic "w1 … w12"] [--mnemonic-stdin] [--index N] [--new]
         [--data-dir DIR] [--config PATH] [--wallet PATH] [--passkey-stdin]
                                 # create data dir + account wallet, exit
any run [--config PATH] [--data-dir DIR] [--mode standalone|managed] [--account ID]
        [--wallet PATH] [--log-level LEVEL]
                                 # start the server (foreground; --addr is the bind address)
any auth login [--mnemonic ...|--mnemonic-stdin|--account ID] [--index N] [--replace]  # POST /v1/auth
any auth pair [--scan] [--device-name NAME] [--replace] [--yes] [--no-qr] [--invert-qr] # relay-only device pairing (joiner)
any auth logout                  # DELETE /v1/auth (managed servers)
any auth discard                 # DELETE /v1/auth/login — end a login that waits for its first sync, remove what it made
any auth status                  # GET /v1/auth
any status                       # GET /v1/health
any token create <name> [--tied-to-account]
                                 # POST /v1/tokens — a full-access token for an app, printed once
any key create <name> [--app SLUG] [--space ID=read|write]... [--all-spaces read|write] [--full-access]
                                 # POST /v1/keys — a lasting key for an outside tool, printed once
any key list                     # GET /v1/keys
any key change <id> <name> [--space ID=read|write]... [--all-spaces read|write] [--full-access]
                                 # PUT /v1/keys/:id — replaces the name and all the access
any key revoke <id>              # DELETE /v1/keys/:id
any key requests                 # GET /v1/key-requests — the tools that wait for your answer
any key approve <code> [--space ID=read|write[:BUNDLE]]... [--all-spaces read|write] [--yes]
                                 # PUT /v1/key-requests/:id — allow a tool that asks for a key
any key deny <code>              # PUT /v1/key-requests/:id
any stop [--data-dir DIR] [--config PATH] [--account ID]
                                 # signal the server serving the data dir's account
any version                      # print the binary version, and the server's when one answers
```

`any init` is the explicit first-run flow. Bare `init` generates a
fresh account under `<root>/<accountId>/`, prints the BIP-39 mnemonic
to stderr once and `{accountId, created}` to stdout; a mnemonic that
cannot be written fails it (exit 1) with the wallet already created.
When any account already exists it is a no-op that lists them. `--mnemonic` /
`--mnemonic-stdin` authorize an EXISTING account: the same phrase
always derives the same account id while the device key is freshly
generated — the supported way to add a second device (never copy
`wallet.key`: that clones the device key and the two peers fight over
one network identity). On a device that holds nothing of the account
this is a login: `init` also prints `"loginPending": true`, and the
next `any run` keeps the account closed until it has synced once
(`02-server.md` § Startup). Prefer `--mnemonic-stdin`; a `--mnemonic` flag
value leaks into shell history. `--new` forces an additional fresh
account; `--index` selects the derivation index for `--mnemonic` and
defaults to 1 — the `any` account index (0 is anytype's, so one phrase
serves both products with distinct accounts). Restoring an account
derived at index 0 needs an explicit `--index 0`.

`any run` does not create wallets (outside an explicit `--wallet` path).
With no account resolvable (fresh root, or several accounts and no
`--account`/`ANY_ACCOUNT` selector) the server starts unauthorized and
waits; `any auth login` (or any client POSTing `/v1/auth`) generates
(no flags), restores (`--mnemonic*`) or selects (`--account`) the
account and boots the SDK in place. `any auth status` shows the
authorization state, the ownership mode with its capability bits, and
every account found in the data dir.

`--mode managed` starts a host-owned server (`02-server.md` § Modes):
it never resolves an account from disk, keeps no wallet (the phrase
arrives over `POST /v1/auth` on every boot, the device key is cached
per account), and prints its control token as the second stdout line
(`CONTROL_TOKEN <hex>`). Driving one from the CLI needs that token —
`--control-token` / `ANY_CONTROL_TOKEN` — on `auth login`, `auth
logout`, `auth login --replace` (switch to another account in
place), `token create`, `key`, `account delete` and `account revert-deletion`. A standalone
server refuses `auth logout` and `--replace`.

Prefer `ANY_CONTROL_TOKEN` over `--control-token`, and `ANY_TOKEN` over
`--api-token`: a flag value is visible in the process list, and neither
appears in `--help` output either way.

Against a standalone server the CLI needs no token from you, tokens
required or not: it reads the server's own from the data dir
(`32-local-auth.md` § The server token). A managed server that requires
tokens takes one in `ANY_TOKEN`; `any token create` with the control token
makes it.

`any auth pair` (joiner) and `any devices pair` (holder) pair a new device
over a relay-only tunnel (`33-pairing.md`). Scan mode reads the `ANYPAIR1`
token from stdin (never a positional argument); prompts, QR art
(`--invert-qr` / `--invert-qr=false` overriding `COLORFGBG`), sanitized
metadata, and `keySent` warnings go to stderr. Non-6-digit codes re-prompt;
at `[y/N]` prompts blank lines re-prompt while `n`, any other non-`y`/`yes`
answer, or `EOF` declines and cancels the session (input typed ahead before a
prompt answers the upcoming prompt; consecutive invalid or blank lines are
capped at 32 attempts before cancelling). `--timeout` bounds
the short RPCs (`GET /v1/auth`, start, code, confirm), while SSE subscribe and
post-claim `POST /v1/auth` are unbounded and `/claim` uses at least 30 s.
On completion stdout prints the sanitized snapshot JSON; on a managed server
`any auth pair` refuses up front on Unix when stdout points to `/dev/null` or
is closed (`>&-`), and otherwise includes the claimed `accountKey` on stdout
(announced on stderr, printed even if the subsequent `POST /v1/auth` fails or
is interrupted — store it securely, because `/claim` is one-shot; `--replace`
passes `replace: true` on managed servers, and without it preflight refuses
when a managed server already runs an account). If writing the JSON to a
broken stdout pipe fails after `/claim`, the CLI exits non-zero without
printing the key to stderr and reminds you to check `GET /v1/auth` before
re-pairing. Signals (`SIGINT`, `SIGTERM`, `SIGHUP` unless ignored, `SIGQUIT`)
cancel an active session; after a managed `/claim`, `POST /v1/auth` gets a
short post-signal grace window and `DELETE` is sent only if `POST /v1/auth`
returns a server HTTP error (if `POST /v1/auth` fails without an HTTP
response — dropped connection or grace timeout — the CLI states that the
login outcome is unknown and points at `GET /v1/auth`; on standalone, if
login already committed before `DELETE`, the CLI reports that the server was
authorized before the signal). Exit codes follow `exit.go`: `1`
user/4xx/rejected/signal, `2` server/5xx/stream cut, `3` transport
unreachable.

`any key create` without an access flag makes a key with no space: it opens
the spaces the tool creates with it. `any key change` needs at least one
flag, and what it leaves out is taken away. What a key opens is in
`32-local-auth.md` § Keys.

`any key approve <code>` answers a tool that asks for a key; the code is the
one the tool shows. It looks the request up by its code, shows who asks and
what for, asks which of your spaces the tool gets for each use, and asks to
confirm. The spaces that carry a mark of the tool come first, and Enter takes
those marked for the use that nobody else is in (`32-local-auth.md` § For the
app that shows the request). All of that is on stderr, and anything but `y` or `yes` allows
nothing and exits 1. With `--space` or `--all-spaces` it only asks to
confirm; with `--yes` it asks nothing and gives what the flags say, which
without either flag gives a new key no space but those the tool creates, and
a key that asks for more nothing more. `:BUNDLE` says
which use of the request the space is for; repeat the flag for a space with
several. `any key deny <code>` refuses the tool.

`any stop` sends no HTTP: it finds the server serving the data dir's
account by its held instance lock, sends it `SIGTERM`, waits for the
lock to be released and prints `{stopped, account, pid}` — so it works
against a wedged server, one on an ephemeral port, and a managed one
alike. With several accounts running under one root pick one with
`--account` (`--account default` names the legacy flat-root account);
an unauthorized standalone server holds no account lock — stop it with
Ctrl-C. `--addr` is refused on `stop` (it resolves by data dir, not
address). Not available on Windows, which has no signal to send: stop
the server with Ctrl-C in its terminal. `POST /v1/shutdown` is the
managed host's path, refused on a standalone server.

### Account

```
any account                                         # GET /v1/account
any account set-metadata --name "..." [--description "..."]
any account set-icon <path> [--name N]              # PUT /v1/account/icon (raw image body; - = stdin)
any account icon [-o PATH]                          # GET /v1/account/icon (bytes to stdout, or PATH + receipt)
any account delete-icon                             # DELETE /v1/account/icon
any account redeem <code>                           # POST /v1/account/access-code
any account limits                                  # GET /v1/account/limits
any account delete --yes                            # POST /v1/account/deletion (deletes the account from the network)
any account revert-deletion                         # DELETE /v1/account/deletion
```

`delete` and `revert-deletion` wait for the reply 75 seconds, or
`--timeout` when that is longer: the server answers within about a
minute.

### Identities (account-global directory)

```
any identities list                                 # GET /v1/identities
any identities get <identity>                       # GET /v1/identities/:identity
any identities icon <identity> [-o PATH]            # GET /v1/identities/:identity/icon (the avatar's bytes)
any identities subscribe                            # SSE: added/updated/removed
```

The account-global, device-local directory of every identity this account
has encountered (across spaces, 1-1s, inbox invites) — profiles plus the
spaces where each was seen. Use it to resolve a display name/icon for an
account id you hold (a chat author, a 1-1 peer). Aliased `any contacts`.
It carries **no rights** — for roles (owner/admin/writer/reader) read
`any members list <spaceId>`. A contact's `name` is empty until their
profile decryption key arrives (shared space / 1-1) and resolves.

### Devices (device registry & active-app election)

```
any devices list                                    # GET /v1/devices — rows + active map + self
any devices register [--name N] [--app slug[=ver]]... [--remove-app slug]...
                                                    # PUT /v1/devices/me (self-row only)
any devices activate <app> [--peer <peerId>]        # POST /v1/devices/activate — claim for THIS device, or hand to --peer
any devices remove <peerId> --yes                   # DELETE /v1/devices/:peerId (permanent for that peer id)
any devices query [--filter ...] [--sort ...] [--limit N] [--offset N] [--total] [--projection ...]
                                                    # POST /v1/devices/query — raw rows
any devices subscribe [same flags]                  # POST /v1/devices/query/subscribe (SSE)
any devices pair [--display | --scan] [--yes] [--no-qr] [--invert-qr]
                                                    # relay-only device pairing (holder)
```

The account's device registry (tech-space `devices` dataset): per-app
install flags and the active-instance election. `os`/`version` are
server-stamped on boot; `register` only sets the caller-owned fields.
`remove` is guarded by `--yes` because tombstones are sticky — a pruned
peer id can never re-register. Election contract and decision matrix:
[devices](23-devices.md). See `33-pairing.md` and the auth summary above for
`any devices pair`.

### Spaces

```
any space create [--name ...] [--description ...] [--icon-cid CID] [--type T] [--any-space-type S] [--parent <spaceId>]   # POST /v1/spaces
any space get    <spaceId>
any space update <spaceId> [--name ...] [--description ...] [--icon-cid CID]   # PATCH
any space settings <spaceId> [--set k=v]... [--set-bool k=true|false]... [--set-num k=N]... [--unset k]...
any space delete <spaceId> --yes                    # delete a space (irreversible)
any space sync   <spaceId>                          # force a head-sync round now
any space retry-push <spaceId>                      # ask the coordinator now to accept a refused child
any space children <spaceId>                        # the child spaces of a parent (its admins and owner)
any space query      [--filter JSON] [--sort ...] [--limit N] [--offset N] [--total] [--projection ...] [--dataset spaces|profile]
any space subscribe  [same flags]                   # windowed space-list SSE
any datasets [<spaceId>]                            # dataset schemas (JSON Schema + x-scope)
any search <spaceId> <query> [--scopes basic,chat,props] [--limit N] [--mode hybrid|fts|vector|title] [--require T ...] [--exclude T ...] [--max-data N] [--passages N] [--filter JSON|@FILE|-]
any backlinks <spaceId> <objectId> [--record ID --dataset NAME | --prop ID] [--kind K ...] [--limit N]
any backlinks --target <any://…> [--kind K ...] [--limit N]         # across every indexed space
any links <spaceId> <objectId> [--record ID --dataset NAME | --prop ID] [--kind K ...] [--limit N]
```

`any backlinks` / `any links` wrap `GET …/objects/:id/backlinks`,
`GET …/objects/:id/links` and `GET /v1/backlinks` — the link index the
search indexer maintains (`docs/13-index.md` § Links; wire shape in
`docs/03-api.md` § Links and backlinks). `--record` + `--dataset` or
`--prop` narrow to one part of the object; `--kind` (repeatable) keeps
only those edge kinds (`mention`, `link`, `card`, `embed`, `relation`);
`--limit` defaults to and caps at 500.

`any search` wraps `POST /v1/spaces/:spaceId/search` — the server's
local FTS + vector index over chats, editor blocks, and properties
(contract in `docs/13-index.md`). Default mode is `hybrid`; without an
embedder configured on the server it degrades to FTS (the reply's
`mode` says which ran). `hybrid` and `fts` list the objects whose name
matches the typed words first (`match` on the hit names the tier);
`--mode title` lists those alone, one hit per object, and takes no
`--scopes` or `--passages`. The `query` accepts `"quoted phrases"`,
`prefix*`, `"phrase pre"*` and `^anchored` clauses on the lexical leg;
`--require` / `--exclude` (repeatable) add
must / must-not terms; `--max-data N` bounds each hit's `data` window
(default 512 runes, `-1` = the whole chunk). `--limit N` counts
records (one hit per record, default 10, max 100); `--passages N`
(max 10) adds a record's next best matching chunks to its hit;
`--filter` (inline JSON, `@FILE`, or `-` for stdin) keeps only hits
whose host object matches an `/objects/query` filter — e.g.
`'{"any.collections":{"$nin":["bin","template"]}}'` to search outside the bin and the templates, or
`'{"any.type":"<typeId>"}'` to search within one type's objects — in every mode
(`docs/03-api.md` § search).

`any space query` / `any space subscribe` wrap `POST /v1/spaces/query`
and `/query/subscribe` (`Service.Query` over the tech-space `spaces`
dataset): a filterable / sortable snapshot and a live SSE stream of the
account's space list. `any space subscribe` prints one JSON frame per
line on stdout, same shape as `any query-subscribe`. Records are the raw
tech-index rows; `GET /v1/spaces` (the mapped `SpaceInfo` list) has no
command.

`any datasets` dumps dataset schemas as JSON Schema with a per-field
`x-scope` (synced / derived / local). With a `<spaceId>` it lists every
dataset the space hosts (`Space.Datasets`); without one it lists the
account's tech-space system datasets (`Service.Datasets`).

`any space sync` wraps `Space.SyncHeads`: it forces an immediate
head-sync (diff) round and blocks until it completes (printing nothing
on success). Use it to converge on demand instead of waiting for the
periodic headsync timer.

`any space update` uses cobra's `Changed` semantics: a flag left unset
leaves the field as-is, a flag set to an empty string clears it.

`any space settings` wraps `PATCH /v1/spaces/:id/settings`
(`Spaces().SetSettings`) — the **account-private** per-space settings
object on the tech-space row, distinct from `any space update` (which
writes the member-replicated name/description/icon). Values are
scalars: `--set` takes the value as a bare string; `--set-bool` /
`--set-num` are the typed variants (explicit flags, no literal
sniffing — the string `"true"` stays writable). All four flags repeat;
keys are single-level (no dots) and not `anySpaceType`. Push reads `notifyMode`
(`all | mentions | none`) from here — e.g.
`any space settings $SPID --set notifyMode=mentions`. Read the object
back off `any space get` (`settings` field) or the raw
`any space query` rows, where it also holds `anySpaceType`. See
`docs/20-push.md` § Settings.

`any space delete` wraps `DELETE /v1/spaces/:id` (`Service.Delete`). It
is irreversible, so it refuses to run without `--yes`. Deletion is
offline-first: the server writes the synced `deleted` tombstone and
reclaims local storage (immediately in the normal case; a partial sweep
failure keeps the storage file so the next boot retries), then drives
the signed coordinator delete in the background. The row stays in the
space list with `status:"deleted"`, so a subsequent `any space query`
still shows it; `any join` with a valid invite brings back a space
another account owns. The delete of an organization the
account owns, or whose owner this device does not know, needs the
network: it is sent to the coordinator first, which is waited for at
most five seconds. While a child space is left it fails with
`space.has_children`, and nothing is changed. Without an answer that
settles it, it fails with `network.unreachable`: nothing is written on
this device, and the deletion can be pending on the network. Run the
command again: it succeeds when the delete is done, by this run or the
one before, and fails the same way while the coordinator gives no
answer. Delete the children with
`any child delete`, then the organization once `any space children`
lists none. A child that no node holds, refused or not pushed yet, is
not in that list and blocks the delete too:
`any space query --filter '{"parentSpaceId": "<organizationId>"}'`
shows the children of the account's own list, and `any space delete`
removes one.

`any space create` wraps `POST /v1/spaces` and prints the new space's
`SpaceInfo`. `--type` is the request's `spaceType`: `any.space`, the
default, or `any.organization`, a space that can have child spaces and
has no guest role. With `--parent` the space is created as a child of
that organization (`Service.CreateChild`; `docs/03-api.md` § Child
spaces): the account is a writer, an admin or the owner of the parent,
and `--type` is `any.organization.space` or not given. A parent whose
live ACL (when loaded) or row shows the account as a reader fails with
`space.parent_permission_denied`, and nothing is created. Creation needs
no network; the network accepts a child when it is first pushed, and
`refusal` on the row names a check it failed. `--any-space-type` is the
request's `anySpaceType`, what the account uses the space for
(`docs/03-api.md` § Spaces). With `--parent` it is the child's own: a
child takes none from its organization.

```
any space create --name Acme --type any.organization
any space create --name Design --parent <organizationId>
```

`any space retry-push` wraps `POST /v1/spaces/:id/retry-push`
(`Service.RetryPush`) for a child whose `refusal` is set. It prints
nothing when the coordinator accepts the space; a refusal is the error,
with the code of the failed check (`acl.limit_reached` for the refusal
`space_limit_reached`).

`any space children` wraps `GET /v1/spaces/:id/children`
(`Service.Children`): `{children: [{id, status}]}`, every child of the
parent as the coordinator holds it. It needs the network and the role
of an admin or the owner in the parent.

Listing `SpaceInfo` rows has no command (`GET /v1/spaces`).

### Child spaces, from the parent side

```
any child members   <childId>                                 # GET /v1/children/:id/members
any child remove    <childId> <identity>...                   # POST …/acl/remove (parent's admin or owner)
any child ownership <childId> --new-owner <identity> [--old-owner-perm reader|writer|admin]   # POST …/acl/ownership (parent's owner, or the child's own owner)
any child delete    <childId> --yes                           # DELETE /v1/children/:id (parent's owner, or the child's own owner; irreversible)
```

These reach a child from outside it and take the child's id alone
(`docs/03-api.md` § Child spaces): `remove` is for an admin or the
owner of the parent, `ownership` and `delete` for the owner of the
parent and for the child's own owner. The account need not
be a member of the child; each call needs the network. `members` prints
`{members: [{identity, permission, status}], rotationPending}` with no
names: the caller holds no key of the child. `remove` does not change
the read key: a device of an admin or the owner of the child changes it
by itself, and `rotationPending` reads `true` until it has.
`ownership` leaves the previous owner `admin` unless `--old-owner-perm`
says otherwise, like `any acl ownership`. `delete` deletes the child
for all its members and refuses to run without `--yes`; `any space
delete` on a child removes the account's own copy unless the account
owns the child. `any space children <parentId>` lists the ids.

### One-to-one (direct) spaces

```
any one-to-one start    <otherIdentity>                       # open/accept a 1-1 by peer identity
any one-to-one accept   <spaceId>                             # accept an incoming pending 1-1
any one-to-one decline  <spaceId>                             # decline an incoming pending 1-1 (sticky)
any one-to-one register <peerIdentity> [--name ...] [--description ...] [--icon-cid CID]   # register an out-of-band incoming request
any one-to-one pending                                        # list incoming pending requests
```

A 1-1 (direct) space is shared by exactly two identities, derived from
both account keys (same id regardless of who initiates). The peer's
account identity is the `id` from their `any account` output, exchanged
out-of-band. `start` reaches out (active immediately); the other side
either discovers it automatically (coordinator inbox → a
`one_to_one_pending` row, listed by `any one-to-one pending`) or has the
app `register` it out-of-band, then `accept` / `decline` it. `decline` is
synced + sticky account-wide; a later `start <peer>` un-declines.
Endpoints + state machine: `docs/03-api.md` § Spaces (and the SDK's
[`docs/13-one-to-one-spaces.md`](https://github.com/anyproto/any-sync-sdk/blob/main/docs/13-one-to-one-spaces.md)). Aliases: `any 1-1`, `any direct`.

### Aggregate

```
any aggregate <spaceId> <objectId> --dataset <name> --pipeline JSON|@FILE|-
any aggregate <spaceId> --properties --pipeline JSON|@FILE|-
any aggregate <spaceId> --all-objects --dataset <name> --pipeline JSON|@FILE|-
```

Runs a MongoDB-style aggregation pipeline (snapshot, no subscribe
variant) — `POST …/aggregate` over a per-object dataset,
`POST …/objects/aggregate` over the per-space `objects` storage
collection with `--properties`, or `POST …/datasets/aggregate` over a
shared dataset across its objects with `--all-objects`. The pipeline is a JSON array of stages.
Optional:
`--group-limit` / `--accum-limit` / `--memory-limit` (blocking-stage
bounds; negative = unlimited) and `--explain` (print the access plan
instead of results). Stage set, examples, and MongoDB divergences in
`14-aggregation.md`.

```bash
any aggregate $SPID $OBJID --dataset chat_messages \
  --pipeline '[{"$group":{"_id":"$creator","n":{"$count":{}}}},{"$sort":{"n":-1,"id":-1}}]'
```

### Editor

```
any editor blocks create <spaceId> <objectId> --type T [--text "..."] [--style JSON] [--parent ID] [--pos LEXID] [--collection NAME]
any editor blocks patch  <spaceId> <objectId> <blockId> [--set JSON] [--unset PATH]... [--collection NAME]
any editor blocks delete <spaceId> <objectId> <blockId> [--collection NAME]
any editor edit          <spaceId> <objectId> --old TEXT --new TEXT [--all] [--collection NAME]
any editor edit          <spaceId> <objectId> --edits JSON|@FILE|- [--collection NAME]
```

`editor blocks` maps 1:1 onto the atomic block write endpoints
(reads go through `any query-subscribe … --dataset <collection>`). Every
editor command takes `--collection` (default `editor_blocks`, the
canonical storage collection an editor dataset with no key declares); pass a
namespaced `<typeId>_<key>` to address a part's own editor. The object
must carry a type whose part declares it (`dataset.not_declared`
otherwise — see `03-api.md` § Parts and modules).

`editor edit` is `PATCH …/editor/:collection/markdown` — targeted oldText →
newText replacements against the rendered markdown. Each `oldText`
must match the current rendering exactly (whole-line fuzzy fallback
tolerates unicode punctuation and trailing whitespace) and, unless
`--all` / `"replaceAll"`, occur exactly once. `--edits` takes a JSON
array of `{"oldText","newText","replaceAll"?}` for a multi-spot batch;
all edits match against the original document and any failure rejects
the whole request. See `docs/03-api.md` § Objects.

```bash
any editor edit $SPID $OBJID --old '- [ ] buy milk' --new '- [x] buy milk'
```

### Chat

```
any chat send   <spaceId> <objectId> --text "..." | --file FILE|-  [--reply-to <msgId>]
                [--agent-name NAME [--agent-debug-link LINK] [--agent-done=false]]
any chat edit   <spaceId> <objectId> <msgId> --text "..." | --file FILE|-
any chat delete <spaceId> <objectId> <msgId>
any chat react  <spaceId> <objectId> <msgId> <emoji>
any chat read           <spaceId> <objectId> <msgId>   # POST …/chat/messages/:msgId/read
any chat read-all       <spaceId> <objectId>           # POST …/chat/read-all
any chat reactions-read <spaceId> <objectId> <msgId>   # POST …/chat/messages/:msgId/reactions-read
```

The `<objectId>` is any object whose type declares a chat part. For
the space's general chat it is the `rootId` of the catalog's
`system:general-chat/v1` bundle — `any catalog setup general-chat
<spaceId>` (§ Catalog below) installs or adopts it and prints the root.

`text` is markdown; `--file -` reads from stdin so multi-line content
pipes in cleanly (`cat msg.md | any chat send … --file -`). Edit and
delete only work on your own messages (server returns 403 otherwise).
React is a toggle — adds the emoji on the first call, removes on the
second. `--agent-name` marks the message agent-authored under that
display name; `--agent-debug-link` and `--agent-done` (default true)
require it (`03-api.md` § Chat). `read` marks a message and everything
before it read, `read-all` the whole chat, `reactions-read` a message's
reactions; they print nothing on success. Read state is the account's,
so an agent never marks read a chat it serves (`16-chat.md` § Things
not to do).

Read and tail messages with the windowed subscribe (§ Subscribe):

```
any query-subscribe <spaceId> <objectId> --dataset chat_messages --sort=-_ver.id,-id --limit 50
```

### Files

```
any file attach   <spaceId> <objectId> <path>|-  [--name N] [--mime M]
                                                 [--variant V --variant-of FILE]
any file list     <spaceId> [--object OBJ] [--limit N]
any file get      <spaceId> <fileId>
any file download <spaceId> <fileId> [-o PATH] [--variant V]
any file status   <spaceId> <fileId>
any file stats    <spaceId>
any file subscribe <spaceId>
any file pin      <spaceId> <fileId>
any file retry    <spaceId> <fileId>
any file offload  <spaceId> <fileId>
any file delete   <spaceId> <fileId> --yes
any file query    <spaceId> <objectId> [--filter J] [--sort K] [--limit N] [--offset N] [--total] [--projection ...]
any file query-subscribe <spaceId> <objectId> [same flags]
any file cache size | free <bytes> | sweep
```

`attach` streams `<path>` (or stdin with `-`) as the raw upload body;
name defaults to the basename and the mime is resolved by the server
(content for binary formats, the stored name's extension for text —
docs/03-api.md § Files; `--mime` overrides). The
printed `FileInfo` receipt normally shows `durable: false` — backup is
background work; watch `any file subscribe` for the `inflight →
durable` flip. `download` writes raw bytes to stdout by default (pipe
them) or to `-o PATH` with a small JSON receipt — the two deliberate
non-JSON outputs in the CLI. A failed `-o` download leaves an existing
file at PATH untouched when its directory is writable. `offload` exits non-zero with
`file.not_durable` while the local bytes are the only copy. `delete`
removes the file for every member (variants cascade with their
original) and refuses to run without `--yes`. `query` /
`query-subscribe` read the cleartext payload rows (docs/17-files.md
§ Reads). See `docs/17-files.md` for the model.

### Subscribe

```
any query-subscribe <spaceId> <objectId> --dataset <name> [--filter JSON] [--sort K] [--limit N] [--offset N] [--total] [--projection ...]
any query-subscribe <spaceId> --properties [same flags]
any query-subscribe <spaceId> --all-objects --dataset <name> [same flags]
```

Opens the windowed query/subscribe stream — `POST …/query/subscribe`
over a per-object dataset, `POST …/objects/query/subscribe` over the
per-space `objects` storage collection with `--properties`, or
`POST …/datasets/query/subscribe` over a shared dataset across its
objects with `--all-objects` — and prints
one JSON object per SSE frame on stdout, `{"event": "<name>", "data": <payload>}`:
`ready`, `snapshot`, `changes`, `closed`. The first `snapshot` is the
query's answer; the stream stays open for live changes. `--sort` is a
comma-separated key list (`-` prefix = descending), and a window
(`--limit` above 0) needs `--sort`; `--total` adds the unbounded match
count and `hasNext`.

```bash
any query-subscribe $SPID --properties --sort -modifiedAt,-id --limit 50 \
  | jq 'select(.event=="changes") | .data[]'
```

`--timeout` does not apply (streams are long-lived). Cancel with
Ctrl-C. See `04-events.md` for the contract.

#### `--projection`

Every windowed query / subscribe command (`any query-subscribe`,
`any space query|subscribe`, `any devices query|subscribe`,
`any file query|query-subscribe`, `any local query`) takes
`--projection`: a comma-separated list of field paths to return, `-`
prefixing an exclusion the way `--sort` prefixes a descending key.

```bash
any query-subscribe $SPID --properties --projection 'any,<typeId>'   # only those subtrees
any query-subscribe $SPID --properties --projection '-_ver'          # everything but the version map
```

`id` always comes back and `_ver` narrows to match the fields you
asked for — never name a `_ver` path. Grammar and the divergences from
mongo: `09-query.md` § Projection.

### Types & properties

```
any type create <spaceId> --name "..." --xkey ... [--description "..."] [--icon-cid ...]
                [--layout '<json>'] [--hidden] [--meta k=v ...]
any type update <spaceId> <typeId> [--name ...] [--description ...] [--icon ...]
                [--layout '<json>'|''] [--hidden[=false]] [--meta k=v|k= ...]
any type list   <spaceId> [--include-hidden]
any type delete <spaceId> <typeId> --yes          # objects of the type keep its id

any type property list   <spaceId> <typeId>
any type property add    <spaceId> <typeId> --name ... --kind string|number|boolean|array|object|datetime
                         [--xkey ...] [--description ...] [--scope synced|account|local]
                         [--x-format '<json>|@FILE|-']
any type property patch  <spaceId> <typeId> <propId> --set '<json>' [--unset <path> ...]
any type property remove <spaceId> <typeId> <propId>

# option convenience (sugar over `property patch`):
any type property option set    <spaceId> <typeId> <propId> <key> [--name ...] [--color ...] [--pos ...]
any type property option delete <spaceId> <typeId> <propId> <key>

# parts — display units owning datasets served by a module
# (03-api.md § Parts and modules):
any type part list   <spaceId> <typeId>
any type part add    <spaceId> <typeId> --draft '<json>|@FILE|-'
any type part patch  <spaceId> <typeId> <partId> --set '<json>' [--unset <path> ...]
any type part remove <spaceId> <typeId> <partId>

# the datasets under a part (03-api.md § Runtime dataset schemas);
# `type part list` shows every dataset with its part, `dataset list` flat:
any type part dataset list   <spaceId> <typeId>
any type part dataset add    <spaceId> <typeId> <partId> --draft '<json>|@FILE|-'
any type part dataset patch  <spaceId> <typeId> <defId> --set '<json>' [--unset <path> ...]
any type part dataset remove <spaceId> <typeId> <defId>
any type part dataset field add    <spaceId> <typeId> <defId> --field '<json>|@FILE|-'
any type part dataset field patch  <spaceId> <typeId> <defId> <fieldId> --set '<json>' [--unset <path> ...]
any type part dataset field remove <spaceId> <typeId> <defId> <fieldId>
any type part dataset index add    <spaceId> <typeId> <defId> --index '<json>|@FILE|-'   # {"key","fields",["sparse"]}
any type part dataset index remove <spaceId> <typeId> <defId> <indexId>

# batch ingest into an id:user dataset (the record id is the
# idempotency key — identical re-runs are no-ops; NAME is the storage
# collection, <typeId>_<key> for a records dataset):
any upsert <spaceId> <objectId> --dataset NAME --records '<json>|@FILE|-'
           [--page-size N] [--trace-id ...]
```

Aliases: `any type property` = `prop`, `any type part dataset` = `ds`,
`remove` = `delete` / `rm`.

`type update` patches the display and rendering slice; cobra's
`Changed` distinguishes an absent flag (keep) from an empty one
(clear), and `--layout ''` clears the layout. `--meta k=v` is
repeatable and per key (a value that parses as a JSON scalar is taken
as such, `k=` unsets); `--hidden=false` unhides. `type list` omits
hidden types (a records-hosting bundle root, a type marked hidden)
without `--include-hidden`. A part draft is the
`PartDraftRequest` shape — `{"key": "body", "datasets": [{"module":
"editor"}]}` declares the editor body in `editor_blocks`; `{"key":
"transcript", "ui": {"type": "table"}, "datasets": [{"key":
"segments", "idRule": "user", "fields": […]}]}` a records dataset in
the namespaced storage collection `<typeId>_segments`.

Parts and layout are a type's alone — a collection has neither
(§ Collections).

`--kind` is pinned; everything descriptive — slug, icon, order, options,
relation targets, per-format config — is the `--x-format` descriptor
(`27-descriptors.md`). `property patch` is the generic `{set, unset}`
write covering rename, the handle and every descriptor path (see
`03-api.md` § Types). `--set` is a JSON map of dotted path → value; a set
targets a leaf, never an object; `--unset` is a repeatable dotted path.
Examples:

```
any type property add S T --name Stage --xkey stage --kind array \
  --x-format '{"type":"choice","options":{"lead":{"name":"Lead","color":"grey","pos":"a0"}}}'
any type property patch S T P --set '{"name":"Priority"}'
any type property patch S T P --set '{"xFormat.options.high.name":"High","xFormat.options.high.color":"red","xFormat.options.high.pos":"a0"}'
any type property patch S T P --set '{"xFormat.config.multiple":true}'
any type property patch S T P --unset xFormat.options.high
any type property option set S T P high --name High --color red --pos a0
any type part dataset field patch S T D F --set '{"description":"Headline","xFormat.icon":"title"}'
```

Writing property values on objects (`POST …/properties/:objectId/set/:ownerId`),
reading an object's raw row (`GET …/properties/:objectId`,
`GET …/objects/:objectId`) and deleting an object
(`DELETE …/objects/:objectId`) have no command (`03-api.md` § Objects,
§ Properties (values on objects)).

### Collections

```
any collection list   <spaceId> [--include-hidden]
any collection get    <spaceId> <collectionId>
any collection create <spaceId> --name "..." --xkey ... [--description "..."] [--icon-cid ...]
                      [--parent ...] [--hidden] [--meta k=v ...]
any collection update <spaceId> <collectionId> [--name ...] [--description ...] [--icon ...]
                      [--parent ...] [--hidden[=false]] [--meta k=v|k= ...]
any collection delete <spaceId> <collectionId> --yes   # members keep its id

any collection property list   <spaceId> <collectionId>
any collection property add    <spaceId> <collectionId> --name ... --kind string|number|boolean|array|object|datetime
                               [--xkey ...] [--description ...] [--scope synced|account|local]
                               [--x-format '<json>|@FILE|-']
any collection property patch  <spaceId> <collectionId> <propId> --set '<json>' [--unset <path> ...]
any collection property remove <spaceId> <collectionId> <propId>
```

A collection is what an object is filed under; a type is what it is. A
collection carries a name, description, icon, `--xkey`, `--parent`,
`--hidden`, `--meta` and property definitions — no parts, no layout. The property
verbs are the type ones on a collection owner, same flags and same
`{set, unset}` patch rules.

`--xkey` is required on create, unique across the space's types and
collections together, and never a handle the usecase catalog declares
(`409 type.xkey_conflict`). `collection update`
uses cobra's `Changed` semantics like `type update`: an absent flag
keeps the value, an empty string clears it, `--hidden=false` unhides.
`collection list` omits hidden collections (the built-in `miniapp` /
`bin`, a collection marked hidden) without `--include-hidden`;
`collection get` resolves hidden ones too. A registered built-in
refuses a metadata write (`400 collection.registered`).

```
any collection create $SPID --name Clients --xkey client
any collection property add $SPID $CID --name Company --xkey company --kind string
any collection update $SPID $CID --hidden=false --meta pinned=true
```

Aliases: `any collection property` = `prop`, `remove` = `delete` /
`rm`. Choice-option sugar (`property option set|delete`) is on the type
group only; patch the descriptor path directly on a collection.

### Objects

```
any object create <spaceId> --type T [--collection C ...] [--properties '<json>|@FILE|-']
any object create <spaceId> --from OBJ [--type T] [--collection C ...] [--properties '<json>|@FILE|-']

any object type set   <spaceId> <objectId> <typeId>

any object collection attach <spaceId> <objectId> <collectionId>
any object collection detach <spaceId> <objectId> <collectionId>
```

An object carries **one type** and **any number of collections**. The
type is required on create (`page` is the plain document) and is never
cleared; collections are optional. `--collection` repeats. `--properties` seeds values keyed
owner → propId → value, the owner being the type or one of the
collections — a value under an owner the object does not have is
refused (`400 dataset.not_declared`).

```
any object create $SPID --type $PAGE --collection $WIKI
any object create $SPID --type $PERSON --collection $CONTACT --collection $INVESTOR \
  --properties '{"any":{"name":"Ada"}}'
```

`object type set` replaces the previous type; the old namespace's
values stay in place as orphan data, read-tolerant. `object type
unset` clears it. `object collection attach` / `detach` are
idempotent, and detaching is not a delete either. `set` and `attach`
pre-flight the id (`404 type.not_found` / `404 collection.not_found`,
`410 object.deleted` for a deleted one, `400 type.not_a_type` / `400 collection.not_a_collection` when it names
the other surface); `unset` and `detach` deliberately pre-flight
nothing — they are the repair path for a bogus id already on the row.

Moving an object to the bin and restoring it are the same two verbs on
the built-in `bin` collection:

```
any object collection attach $SPID $OBJID bin     # to the bin
any object collection detach $SPID $OBJID bin     # restore
```

Attaching stamps `bin.movedAt` / `bin.movedBy`; detaching clears the
`bin` namespace. Ordinary listings exclude bin members and templates
with `{"any.collections": {"$nin": ["bin", "template"]}}` (`09-query.md`).

`--from OBJ` copies an object instead of starting empty: its type, its
collections minus the built-in markers (`miniapp`, `bin`, `template`),
its values and its parts' records. `--type` is then optional and must
match the source; `--collection` adds to the copied set; `--properties`
overrides copied values. A source filed under `template` is a template:
the new object is stamped `any.template` (`31-templates.md`):

```
any object create $SPID --from $TEMPLATE --properties '{"any":{"name":"Weekly review — 13 Oct"}}'
any object create $SPID --from $OBJID --collection template \
  --properties '{"template":{"title":"Weekly review","version":1}}'   # save as template
```

### Bundles

```
any bundle ensure  <spaceId> --body '<json>|@FILE|-'
any bundle list    <spaceId>
any bundle get     <spaceId> <bundleId>
any bundle resolve <spaceId> <bundleId> <loserRootId>
any bundle uninstall <spaceId> <bundleId>
any bundle child   <spaceId> <bundleId> --seed SEED --type T [--collection C ...]
```

`ensure` takes the `BundleEnsureRequest` body (`03-api.md` § Bundles)
— the id, the root strategy (`derived`) and what the root declares:
`parts` (the datasets a module serves), `properties` (each property
with an `xKey`; the property id derives from it) or an `xKey` (the
handle; alone it declares a marker), plus `layout` and `hidden`.
`collection: true` declares a **collection** instead of a type:
`properties` are its columns, and `parts` / `layout` are refused
(`400 request.invalid_field`). `rootType`, `rootCollections` and
`rootProperties` bind the root itself — the one type it carries, the
collections it is filed under at birth, and its initial values keyed
owner → propId → value. `rootType` is required when the body declares
nothing (every object has a type; `page` for a plain document) and
refused next to a declaration: a declaring root carries its marker in
`any.type`, and it hosts its own records and values with no flag and no
self-membership.
Adopt-or-install: the reply carries the converged row and
whether THIS call installed it. `get` and `list` answer only once the
space's registry has reached this device (`409 bundle.not_ready`
until then). `resolve` deletes a losing
root after its content was merged; `uninstall` deletes the install,
its losing roots then the winner, once every one of them is on this
device; `child` derives a setup object
under the winner, `--type` and `--collection` binding it on first
materialization. Bundle ids are passed verbatim (`favorites/v1`);
the CLI encodes the path. Ids under `system:` are the server's and are
refused.

### Catalog

```
any catalog list
any catalog get   <usecaseId>
any catalog setup <usecaseId> <spaceId>
```

The server's embedded usecase catalog (`03-api.md` § Catalog,
`28-well-known-bundles.md`): `list` and `get` print the entries as
declared; `setup` sets a usecase up in a space, its `requires` first —
adopt-or-install per bundle, idempotent, resumable after a failure —
and prints every bundle touched with the converged row, whether THIS
call installed it, `typeId` or `collectionId` (whichever the bundle
declares) and the xKey → propId map. Usecase ids are slugs (`wiki`,
`general-chat`, `crm`), passed as-is. `make
catalog-validate [FILES=…]` checks the catalog file itself — a build
step in the repo, not a CLI command.

### Members, invites & ACL

```
any members list      <spaceId>
any members me        <spaceId>
any members get       <spaceId> <identity>
any members requests  <spaceId>
any members subscribe <spaceId>          # SSE: added/changed/removed

any invite create     <spaceId>
any invite list       <spaceId>
any invite get        <spaceId> <recordId>   # carries inviteToken on the minting account's devices
any invite revoke     <spaceId> <recordId>
any invite revoke-all <spaceId>
any invite guest-key        <spaceId>    # mint/return the public read-only token (owner)
any invite guest-key-revoke <spaceId>    # rotate the read key; old guest tokens die
any invite pending                       # direct-add invites awaiting approval
any invite accept     <spaceId>          # accept a direct-add invite (loads the space)
any invite decline    <spaceId>          # decline (sticky; accept later overrides)

any join --token <invite> [--name N] [--description D] [--icon-cid CID]

any acl accept       <spaceId> --record <requestRecordId> [--permission none|reader|guest|writer|admin]
any acl decline      <spaceId> --identity <identity>
any acl grant        <spaceId> <identity> <permission>
any acl remove       <spaceId> <identity>...
any acl add          <spaceId> <identity>[,<identity>...] <permission> [--name N] [--description D]
any acl ownership    <spaceId> --new-owner <identity> [--old-owner-perm P]
any acl self-remove  <spaceId>
any acl cancel-join  <spaceId>
any acl stop-sharing <spaceId>
```

`any join` takes the token `any invite create` printed; `--name` /
`--description` / `--icon-cid` ride the join record. `acl accept`
grants `writer` unless `--permission` says otherwise; `acl ownership`
leaves the old owner `admin` unless `--old-owner-perm` says otherwise.

An organization and its child spaces have no guest role: there
`invite guest-key` and `invite guest-key-revoke` fail with
`acl.no_guest_role`, and so do `acl accept`, `acl grant` and `acl add`
at `guest`.

`any acl add` adds accounts **by identity** — the whole comma-separated
batch lands in one ACL record, and each added account is notified through
the coordinator inbox (durable, retried): on their side the space shows
up as an `invite_pending` row (`any invite pending`), which they resolve
with `any invite accept` / `any invite decline`. Decline is synced +
sticky account-wide but non-terminal — a later accept overrides it; the
declined account stays on the ACL. An add that names an account with a
role in the space, a declined one included, fails with
`acl.already_member`, and nobody of the batch is added. An add that
names one identity twice fails with `request.invalid_field` when no
account of the batch has a role in the space, and with
`acl.already_member` when one has.

### Sync status

```
any sync-status space     <spaceId>                  # rolled-up state
any sync-status object    <spaceId> <objectId>       # per-object state
any sync-status subscribe                            # account-wide SSE stream
any sync-status subscribe <spaceId> <objectId>       # per-object SSE stream
```

There is no `peers` command: `GET …/sync-status/peers` returns 501.
`any debug space <spaceId>` reports per-peer headsync counters.

`subscribe` emits one JSON object per SSE frame on stdout — the same
wrapper as `any query-subscribe`:

```
{"event": "ready",   "data": {}}
{"event": "status",  "data": {"spaceId":"…","state":"syncing", … }}
{"event": "lagged",  "data": {"total": 3}}
{"event": "closed",  "data": {"reason": "server_shutdown"}}
```

### Read state

```
any read-state unread <spaceId> [--cursor C] [--limit N]   # GET …/read-state/unread
```

Lists the changes that became unread on this device after the cursor,
oldest arrival first, and prints the cursor for the next call. Without
`--cursor` it lists nothing and prints a cursor at the present
(`03-api.md` § Read state). Marking read is `any chat read…`.

### Events

```
any events publish --type TYPE [--scope device|account|space] [--space ID]
                   [--target X] [--data JSON|@FILE|-]    # POST /v1/events
any events subscribe [--scope S]... [--type T]... [--space ID]... [--target X]...
                                                          # GET /v1/events/subscribe (SSE)
```

The account-wide ephemeral event bus (full contract:
`docs/21-events.md`). `--scope` defaults to `device`; `account` reaches
every device of the account, `space` (with `--space`) every member of
the space, both over the SDK pub/sub. `publish` prints the
`{subscribers}` reply (local matches; 0 = nobody listening, still
success). `subscribe` filter flags are repeatable — AND across
dimensions, OR within one; `--type` takes an exact type or a `x.*`
prefix — and it emits one JSON object per SSE frame on stdout, same
wrapper as `any query-subscribe`:

```
{"event": "ready",  "data": {}}
{"event": "event",  "data": {"type":"ui.open_space","scope":"device","data":{…},"sender":{…}}}
{"event": "closed", "data": {"reason": "server_shutdown"}}
```

UI navigation example:

```
any events publish --type ui.open_space  --data '{"spaceId":"SPACE"}'
any events publish --type ui.open_object --data '{"spaceId":"SPACE","objectId":"OBJ"}'
any events subscribe --type 'ui.*'
```

### Processes

```
any process list                        # GET  /v1/processes
any process cancel ID [--identity X]    # POST /v1/processes/:id/cancel
```

The live process view over the event bus (full contract:
`docs/22-processes.md`) — last-event-wins, in-memory, staleness-swept.
`cancel` emits `process.cancel` toward the owner, who reacts and
emits the terminal event; when several publishers run the same id it
exits 1 with `409 process.ambiguous` — pass `--identity` to pick one.
Registration/progress/finish are owner API calls (agents use the HTTP
endpoints); watch the raw frames with
`any events subscribe --type 'process.*'`.

### Local store

```
any local meta                                        # GET    /v1/local/meta
any local collections [--scope account|space] [--space ID] [--count]   # GET /v1/local/collections
any local ensure NAME [--space ID] [--index a,-b]... [--unique-index k]...   # PUT /v1/local/collections
any local drop NAME [--space ID] --yes                # DELETE /v1/local/collections
any local insert NAME [--space ID] --doc JSON         # POST   /v1/local/insert   (object or array; @FILE / -)
any local upsert NAME [--space ID] --doc JSON         # POST   /v1/local/upsert
any local update NAME ID [--space ID] --modifier JSON [--upsert]        # POST /v1/local/update
any local delete NAME [ID...] [--space ID] [--filter JSON] --yes        # POST /v1/local/delete
any local get NAME ID [--space ID]                                      # POST /v1/local/get
any local query NAME [--space ID] [--filter JSON] [--sort a,-b] [--limit N] [--offset N] [--total] [--projection ...]   # POST /v1/local/query
any local aggregate NAME [--space ID] --pipeline JSON [--group-limit N] [--accum-limit N] [--memory-limit N] [--explain]
any local indexes NAME [--space ID] [--ensure a,-b]... [--unique-ensure k]... [--drop NAME]...       # POST /v1/local/indexes
any local export [--scope account|space] [--space ID] [--names a,b] --out FILE   # GET  /v1/local/export  (- = stdout)
any local import FILE                                 # POST   /v1/local/import  (- = stdin)
```

Device-local, never-synced storage collections
(`docs/26-local-store.md`). NAME is always the first argument;
`--space ID` binds the collection to a space, otherwise it is account-scoped.
`drop` and `delete` refuse without `--yes` — local data has no automatic backup.
Pipelines name sink / lookup collections by their `storageName` (shown
by `collections`). `export` writes the named collections (all in scope
without `--names`) as one gzip'd anyenc stream; a failed export exits
non-zero and leaves an existing `--out` file untouched when its
directory is writable. `import` recreates
them — same names, indexes, documents (upsert) — on the server it is
pointed at, whether or not their spaces exist there.

### Push notifications

```
any push token set --platform ios|android --token TOKEN   # POST /v1/push/token
any push token revoke                                      # DELETE /v1/push/token
any push token status                                      # GET /v1/push/token (local state)
any push subscriptions                                     # GET /v1/push/subscriptions
```

Device-token registration and the account's server-held push topic
subscriptions (full contract: `docs/20-push.md`). All four need a push
node on the server (`push.peerId` / `push.addrs`, or the production
default — `05-config.md`) — otherwise `409 push.disabled` (exit 1).
`token set` / `token revoke` print nothing on success; `token status`
reports the LOCAL persisted state (no push-node round trip);
`subscriptions` rows are raw `{spaceKey, topic}` pairs — `spaceKey` is
the base58 space push public key, not a spaceId. Notify preferences are
set via `any space settings <spaceId> --set notifyMode=…` (per-space
default) and the `chat.notifyMode` property on a chat object (per-chat
override).

### Debug (diagnostic)

```
any debug space  <spaceId>                  # per-peer headsync counters (in-memory)
any debug object <spaceId> <objectId>       # tree + sync snapshot (one-shot; walks the tree)
any debug p2p                               # GET /v1/debug/p2p — LAN + global layers, known peers
any debug neural-engine [--function s128]   # no server: Core ML plan, load and predict times per function
```

`any debug neural-engine` runs in the CLI process, without a server, on
an Apple Silicon Mac. It takes the pinned Core ML package of
`embeddinggemma-2` from `<root>/models` (`--data-dir` / `--config` pick
the root, as for `any run`), checks it against its pin, compiles it
into a temporary directory that it removes at the end, also when it is
interrupted, and for each
function (or the ones named with `--function`, repeatable) loads it,
predicts once, times 50 predictions of a text three quarters of the
function's length, and then reads Core ML's compute plan. Progress goes
to stderr, which may be closed without stopping the run, and the result
to stdout:

```
{
  "model": "embeddinggemma-2",
  "package": "embeddinggemma-2-<digest>",
  "host": "<chip>, macOS build <build>",
  "compileMs": …,
  "functions": [
    {
      "function": "s128",
      "loadMs": …, "firstPredictMs": …,
      "speedTokens": …, "msPerText": …, "textsPerSecond": …,
      "planMs": …,
      "neuralEngine": …, "gpu": …, "cpu": …, "unknown": …,
      "cpuCore": ["<operator>", …],
      "unknownCore": ["<operator>", …],
      "placement": "on"
    }
  ],
  "embedderPids": [ … ],
  "note": "…"
}
```

`loadMs` is the function's first load from the model this command
compiled, the step the embedder takes after compiling the package on
its first start; `planMs` is the plan read after that load. The
compiled model the embedder keeps beside the package is neither read
nor written. The four counts are the operations Core ML plans on each device and the
ones it names no device for; `cpuCore` and `unknownCore`, absent when
empty, list the convolution, matmul, linear and softmax operators among
the CPU's and the unknown ones. `placement` is the verdict on the plan: `on` (more
than 100 operations on the Neural Engine and no core operator on the
CPU), `off`, or `unknown` when the answer depends on operations the
plan names no device for. A plan that fails leaves `planError` and no
`placement`; a load or prediction that fails leaves `error` and the
timings it did not reach at `0`; the other functions are still
measured. An embedder child running Core ML when the command starts
may contend for the Neural Engine: its pid is listed in `embedderPids`
with a `note`, and the times can be higher. The first `SIGINT` or
`SIGTERM` stops the run and removes the temporary directory; a second
one ends the process at once (exit `130` after `SIGINT`, `143` after
`SIGTERM`), inside a Core ML call too and also when the shell started it
with interrupts ignored, and can leave the directory behind. Once the
directory is removed, while the result or the error is written (which a
full pipe can hold up), the first one ends the process at once. Exit `1`
with `unsupported: …` off an Apple Silicon Mac, in a virtual machine,
without a Neural Engine and in a build without the local embedder; exit
`1` too when the package is not installed or is not the pinned one,
before anything is compiled, and when the result cannot be written to
stdout (a reader that went away, say).

### Local discovery

```
any local-discovery                         # GET /v1/local-discovery — is mDNS announce+browse on
any local-discovery on|off                  # PUT /v1/local-discovery — switch it, no restart
```

Works before `any auth login`: the answer is held for the process and
every engine boot starts discovery in that state (`03-api.md` § Local
discovery). On a managed server `off`/`on` needs the control token.

Diagnostic surface; **not stable** — fields move with the SDK's
`DebugAPI`. Production callers read `any sync-status`. `any debug
object` locks the object tree and walks every change, so don't poll it
in a tight loop.

## Global flags

```
--addr <host:port>     # where the server is; default: the address the ONE
                       # running server under the data dir recorded
                       # (<account-dir>/server.addr; --account / ANY_ACCOUNT
                       # picks among several), else 127.0.0.1:2046. An
                       # unauthorized server holds no account lock and is not
                       # discovered — pass --addr to reach it on a non-default port
--control-token <hex>  # managed server's control token (or ANY_CONTROL_TOKEN);
                       # sent as X-Any-Control-Token on every request
--api-token <token>    # the token to call with (or ANY_TOKEN), sent as
                       # Authorization: Bearer; default: the standalone server's
                       # own, when --addr is a loopback IP and its data dir is ours
--timeout <duration>   # request timeout; default 30s
--verbose              # log HTTP request/response to stderr
```

Pretty-printed JSON is the only output format.

## Input formats

- JSON-valued flags (`--body`, `--draft`, `--field`, `--x-format`,
  `--records`, `--pipeline`, `--edits`, `--data`, `--doc`, `--modifier`,
  local `--filter`) take inline JSON, `@FILE`, or `-` for stdin.
- `--filter` on the windowed query commands, `--set` on the patch
  commands, `--style` and `--layout` take inline JSON.
- Scalar flags (`--name`, `--kind`, etc.) set simple fields on the body.
- `--sort` and `--projection` are comma-separated lists; a `-` prefix
  means descending / exclude.

## When the server isn't running

Exit 3 with:

```
any: cannot reach server at 127.0.0.1:2046
  start it with `any run` in another terminal
```

No auto-start.
