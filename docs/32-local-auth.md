# Local auth

Who may call the server on this machine. The server listens on loopback
only, so every caller is a program on the same machine; a token says
which of them may call it, a key also says which spaces it may see, and
the owner's credential says who may operate it.

By default the token is optional: a call without one is served, but for
the owner's operations of a managed server. With tokens required, every
call needs a credential but `GET /v1/health` and the two with which a tool
gets its key (§ Requiring tokens). Either way
**a token that is sent is checked**: a wrong one is refused, never treated
as no token.

## Credentials

| Credential | Sent as | Opens |
|---|---|---|
| none | — | while tokens are optional: everything, but for the owner's operations of a managed server; once they are required: `GET /v1/health`, asking for a key and collecting it (§ Asking for a key) |
| app token | `Authorization: Bearer <token>` | everything but the owner's operations |
| key | `Authorization: Bearer <key>` | the spaces the user chose (§ Keys) |
| server token, standalone server only | `Authorization: Bearer <token>` | everything |
| control token, managed server only | `X-Any-Control-Token: <token>` | the owner's operations, and nothing else |
| file link, managed server only | `?sig=<signature>` in the URL | one file or avatar, to read (§ File links) |

A token is 32 random bytes in hex, an opaque string to the client, and a
key is a token too. The server keeps the SHA-256 of each: of app tokens
and the server token in memory, of keys in the account's database. No
token appears in a log, an error or the debug output.

On a managed server the control token opens the owner's operations only:
a host that also reads and writes data creates an app token for that. A
request can carry both headers. A wrong app token is refused on every
route; the control header is read on the owner's operations and ignored
elsewhere, so there a wrong one changes nothing.

## Owner's operations

No app token and no key ever opens them, whether or not tokens are
required.

| Operation | Route |
|---|---|
| create an app token | `POST /v1/tokens` |
| list, create, change and revoke keys | `GET` / `POST /v1/keys`, `PUT` / `DELETE /v1/keys/:id` |
| list the requests for a key, allow or deny one | `GET /v1/key-requests`, `PUT /v1/key-requests/:id` |
| open, switch or sign out the account | `POST` / `DELETE /v1/auth` |
| derive an account seed from a mnemonic | `POST /v1/auth/derive` |
| end a login that waits for its first sync | `DELETE /v1/auth/login` |
| pair a joining device or a new device | `/v1/auth/pair/*`, `/v1/devices/pair/*` |
| delete the account, or revert that | `POST` / `DELETE /v1/account/deletion` |
| switch local discovery | `PUT /v1/local-discovery` |
| stop the server | `POST /v1/shutdown` |

**Managed**: without the right control token they answer `403
control.forbidden`, whether or not tokens are required, and ahead of a
body of the wrong type (`415`) and a missing account (`401
auth.required`). A wrong app token beside it (`401`), a body
declared over the limit (`413`) and, with tokens required, a foreign `Host`
are refused first.

**Standalone**: with an app token or a key they answer `403 token.forbidden`.
A call without any token is served while tokens are optional, and answers
`401 token.invalid` once they are required.

What each mode accepts at all is a separate question, answered after this
one: a standalone server refuses logout, an account switch and
`POST /v1/shutdown` to its owner too (`02-server.md` § Modes).

## App tokens

```json
// POST /v1/tokens
{ "name": "any-ui", "tiedToAccount": false }
// 201
{ "token": "5f0c…" }
```

The reply is the only place the token ever appears. `name` is required and
goes to the server log next to "app token created". The CLI form is `any
token create <name> [--tied-to-account]`.

It works before any account is open, so a host gets its token first and
signs in after.

| | plain | `tiedToAccount: true` |
|---|---|---|
| logout, account switch | survives | ends |
| the server stops | ends | ends |
| needs an open account | no | yes: `401 auth.required`, or `503 auth.login_pending` while a login waits |

A token gives the account that is open. A program that should lose access
when the user signs out gets a tied one. The logout ends its streams with
`closed{reason: deauthorized}` like all others of the account, and its calls
answer `401 auth.required` until an account opens and `401 token.invalid`
from then on. `POST /v1/account/deletion` only schedules the deletion and
leaves the account open, so tied tokens live on until the logout.

Every app token ends with the server. What `401 token.invalid` asks for
depends on who gets it:

- **The host**, which holds the owner's credential, drops its token first
  and then creates a new one: a request that carries the old token is
  refused, the one that creates the new token too. On the command line
  that means `ANY_TOKEN` must be unset or replaced before `any token
  create`.
- **A client that uses the server's own token** reads its file again.
- **A program that was given its token** stops and tells its host, which
  decides whether it gets a new one. A tied token that ended on a logout
  or a switch has done its job: the account that opens next is not a
  reason to replace it.

It says nothing about the account, so it is no reason to send the user to
a sign-in screen. That one is `401 auth.required`: no account is open.

**While no account is open, a token the server does not know answers `401
auth.required`**, on every route: it may be a key, and those are known
only with their account (§ Keys). An app token of an earlier run gets the
same answer, from `POST /v1/auth` and `POST /v1/tokens` too. So a host
drops that token before it signs in, and a client that uses the server's
own token reads its file again before it shows a sign-in screen.

## File links

An `<img>` or a `<video>` cannot send a header. So the app that holds the
control token of a managed server signs the URL instead, and the element
loads it as it is. Use a link wherever a URL goes straight into an element
or a player. A request your own code makes sends its token.

Three routes take a link, to read only:

- `GET /v1/spaces/:spaceId/files/:fileId/content`
- `GET /v1/account/icon`
- `GET /v1/identities/:identity/icon`

```
linkKey = HMAC-SHA256(key: control token, message: "any file links v1")
sig     = HMAC-SHA256(key: linkKey, message: accountId + "\n" + path), in hex
link    = path + "?sig=" + sig
```

- The first key is the text of the control token, as `X-Any-Control-Token`
  has it: do not decode its hex. The second is the 32 bytes of `linkKey`,
  not their hex.
- An app that chooses the control token itself takes 32 random bytes, in
  hex. Whoever has a link can test guesses at the token without the server.
- `accountId` is the id of the open account, as `POST /v1/auth` returned it.
- `path` is the path of the URL as it is sent, percent-encoding included,
  without the address and without the query.
- `sig` is 64 lowercase hex digits.

An example to check your code against:

| | |
|---|---|
| control token | `0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef` |
| `linkKey`, in hex | `7c82d7911cc40dee0f261dad0712327cb4d58533edeaeb3a620b4ac865017b34` |
| `accountId` | `A7exampleAccount` |
| `path` | `/v1/spaces/bafyexamplespace.1a2b3c/files/examplefile/content` |
| link | `/v1/spaces/bafyexamplespace.1a2b3c/files/examplefile/content?sig=072fc973df33cc635eca7b84521d9b4861c3812dd9faf84c546b743821a8084e` |

The app makes its links itself, without a call to the server. Only the path
is signed: `variant` and parameters of your own, such as `v=2` for a new
avatar, go beside `sig`, and a thumbnail has the signature of its original.
`Range` works as with a token.

**A link stays the same as long as the control token and the account do**,
so a cache can keep what it has loaded. It has no time limit.

| What happens | The links you have |
|---|---|
| another account opens | `401 token.invalid`: sign again with the new `accountId`. They work again once their own account is open |
| no account is open | `401 auth.required`: they work again once their account is open |
| the server restarts with the same control token, or moves to another port | their signatures stay right. The address is a part of the URL too, so a new port needs new URLs |
| the server starts with another control token | `401 token.invalid`: sign again |

An app that runs the server in its own process keeps one control token for
its life, and the port as long as it can:

- `SetDeviceState` gives a dead listener its old port back, or another one
  when that is taken, without a restart (`08-clients.md` § 19).
- After a stop, start again on the address the server had. If another program
  has the port, the start fails with `embedded.CodeAddressInUse` (code `10` on
  iOS and Android). Then start on another one.

When the address changed, put the new one into your URLs and reload the
players; the signatures stay.

**What a page may get.** Finished links, or the link key, if it makes the
links itself. The link key opens the files and avatars of the open account,
to read, and nothing else. Never give a page the control token. Whoever has
a link can load that file, so keep links out of your logs; the server logs
the path only.

**How it is checked.** An `Authorization` header wins, and `sig` counts only
without one. While tokens are optional a right `sig` works too, and a wrong
one is refused like a wrong token, so an app can always sign. On every other
route `sig` means nothing, and on a standalone server too: that one has no
control token, and its clients send their token.

## Keys

A key is for a tool that is not ours, such as an agent runtime. It lasts
until it is revoked, belongs to one account on one device, and opens the
spaces the user chose, each to read or to read and write. **A key for one
space neither reads nor changes another.**

```json
// POST /v1/keys
{ "name": "Any Agents", "app": "any-agents",
  "spaces": [ { "spaceId": "bafy…", "access": "write" } ] }
// 201
{ "key": "9c1e…", "id": "1f0a…", "name": "Any Agents", "app": "any-agents",
  "spaces": [ … ], "createdAt": "2026-01-01T10:00:00Z" }
```

The reply is the only place `key` ever appears; the rest of it is the key's
record. The CLI form is `any key create`, `list`, `change` and `revoke`
(`01-cli.md`). A tool can also ask for its key, and the user allows it
(§ Asking for a key).

| Field | |
|---|---|
| `name` | required, may change. Nothing verifies it |
| `app` | the slug of the tool: lowercase letters, digits and `-`, at most 64 characters. A bad one is refused, not fixed. It never changes. Not `any`, `any-ui` or `bao`; absent on a key that belongs to no app |
| `spaces` | `[{spaceId, access}]`, `access` is `read` or `write`; `write` includes `read` |
| `allSpaces` | `read` or `write`: every space, the ones to come too, bao's included. An entry in `spaces` wins over it |
| `fullAccess` | opens what an app token opens. Stands alone |

A key may start with no space at all and create its own. The tech space is
never one of a key's spaces, with `allSpaces` neither.

`GET /v1/keys` answers `{"keys": [...]}` with the records. `PUT
/v1/keys/:id` takes the body of the create without `app`, replaces the name
and all the access, and answers the new record. `DELETE /v1/keys/:id` revokes
the key: `204`. `GET /v1/keys/me` tells a tool what its own key opens, with
`wanted` when the tool has asked for spaces (§ The answer for each use), and
an app token `{"fullAccess": true}`; without a token it is `401
token.invalid`. `lastUsedAt` is absent until the first use; it is saved every
few minutes and when the account closes, so a crash can lose the last of it.

| Error | When |
|---|---|
| `400 request.invalid_field` | a bad `app`, an access other than the two, a space named twice, `fullAccess` beside another |
| `404 space.not_found` | `spaces` names what is no active space of the account, or the tech space |
| `404 key.not_found` | the account has no such key |

A space that is deleted stays in the `spaces` of a key. Leave it out of the
next `PUT`, which refuses it like any other that is not active.

### What a key without full access opens

| | |
|---|---|
| in its spaces | the objects, types, collections, files, chats, search, history and bundles; the name, description and icon of the space; reading the members and the sync status |
| bundles under `app:` | reads all of them; installs, changes and removes those of its own app, `app:<app>/…`. A key without an `app` changes none |
| `POST /v1/catalog/:usecaseId/setup` | into a space it writes |
| `GET /v1/spaces` | lists its spaces only |
| `GET /v1/spaces`, `GET /v1/spaces/:spaceId` | without `push`, `settings` and `anySpaceType`; `parentSpaceId` only when that is one of its spaces |
| `POST /v1/spaces` | an ordinary space: no `parentSpaceId`, no `anySpaceType`, `spaceType` absent or `any.space`. The space joins the key, to read and write |
| `PUT /v1/devices/me` | sets `apps.<its own app>`, and nothing else |
| `GET /v1/account` | without `techSpaceId` and `deletion` |
| `/v1/catalog`, `/v1/openapi.json`, `/v1/keys/me` | as they are |

Everything else answers `403 token.forbidden`: another space, a write with
a key that reads, and what spans spaces or the account, such as events,
processes, identities, push, the local store and `spaces/query`. So do
changing members, invites, guest keys, a space's settings and deleting a
space.

A key that writes a space can delete the root object of another app's bundle
like any other object there, and the bundle goes with it.

An id of another space in a request finds nothing, as an unknown id does.
One thing still shows: a refused property write that names a type of
another space can list the names of that type's properties.

### Revoking and changing

Both count from the next call on: a revoked key answers `401
token.invalid`, a changed one goes by its new access. Either ends all open
streams of the key with `closed{reason: deauthorized}`; after a change the
tool opens again those it still may. A request that already runs finishes.
A space that the key creates ends no stream.

A tool tells two refusals apart:

- `401 auth.required`: no account is open, as during a restart of the app
  or before a sign-in, so the server cannot check the key. The tool keeps
  its key and tries again later.
- `401 token.invalid`: an account is open and has no such key. The key was
  revoked, or the user has switched to another account, and then it works
  again once its own is open. The tool can't tell which, so it keeps the key,
  pauses, tells the user, and tries the key again now and then. **It asks for
  a new key only when the user starts that**, without sending the old one
  along (§ Asking for a key).

So store a key together with the `id` of its account, from `GET /v1/account`.
A new key replaces the one of the same account and no other.

## Asking for a key

A tool without a key asks for one and shows a short code. The user sees the
request in the app or in the terminal, compares the code, picks the spaces
and allows it. The tool then collects its key. Nothing is typed into the
tool.

### For the developer of a tool

**Find the server.** It listens on `http://127.0.0.1:2046`, unless the user
gives your tool another address. `GET /v1/health` answers without a key.
While its `tokensRequired` is `false` or absent, every call is served without
one and you need none; with `true`, ask.

**1. Ask.** No token is needed. `app` is the slug of your tool, by the rule
of `app` in § Keys, and stays the same forever. `wanted` names each use you
have for a space, or is left out.

```json
// POST /v1/key-requests
{ "app": "any-agents", "name": "Any Agents",
  "wanted": [
    { "bundle": "app:any-agents/private", "title": "Memories and sessions", "access": "write" },
    { "bundle": "app:any-agents/team", "title": "Shared with your team", "access": "write" } ] }
// 201
{ "id": "7d1c…", "secret": "e02b…", "code": "K7P4QX", "expiresAt": "2026-01-01T10:05:00Z" }
```

`bundle` is the id of the bundle that marks a space for this use:
`app:<your slug>/<use>`, where you choose `<use>`, by the rule of `app` too.
You install it yourself in step 5. `title` is for the user to read, also if it
names a space: nothing in the answer depends on it.

**2. Show the code**, with both ways to answer: "Allow Any Agents in Any,
code K7P4QX, or run `any key approve K7P4QX`". The command is for a server the
user runs themselves; an app that runs its own server asks in its window.

**3. Collect**, every second or two until `expiresAt`. Wait at least 5 s for
each reply: the server may take two to look into the spaces, and the key is
lost with a reply that you don't wait for. `GET /v1/keys/me` takes as long.

```json
// POST /v1/key-requests/7d1c…/collect
{ "secret": "e02b…" }
// 200, the user has not answered yet
{ "status": "waiting" }
// 200, the user has allowed it
{ "status": "allowed", "key": "9c1e…",
  "id": "1f0a…", "name": "Any Agents", "app": "any-agents",
  "spaces": [ { "spaceId": "bafy…", "access": "write" }, { "spaceId": "bafz…", "access": "write" } ],
  "createdAt": "2026-01-01T10:01:30Z",
  "wanted": [
    { "bundle": "app:any-agents/private", "state": "approved",
      "spaces": [ { "spaceId": "bafy…", "access": "write", "installed": true, "shared": false } ] },
    { "bundle": "app:any-agents/team", "state": "approved",
      "spaces": [ { "spaceId": "bafz…", "access": "write", "installed": false, "shared": true } ] } ] }
```

| Answer | What to do |
|---|---|
| `403 key_request.denied` | the user said no: stop, and do not ask again by yourself |
| `404 key_request.not_found` | the request is over: its time is up, it was collected, the account was closed, or the key it was made with was revoked. Also for a wrong secret. Ask again if you have no key |
| `401 auth.required`, `503 auth.login_pending` | the account of the request is not open any more, so the request is over too |

**4. Keep the key** where only the user can read it, and send it as
`Authorization: Bearer <key>`. The key comes once: a second collect is a
`404`. What else it opens and how it ends is in § Keys. If you lose it and ask
again, you get a second key and the first goes on: tell the user to revoke it
in the app or with `any key list` and `any key revoke <id>`.

**5. Go through `wanted`** (§ The answer for each use) and install your
bundle in each approved space with `access: "write"` and `installed: false`.
That marks the space, also for the user's other devices and for its members.
A space you only read you use as it is, without the bundle.

```json
// POST /v1/spaces/bafz…/bundles
{ "id": "app:any-agents/team", "name": "Any Agents", "xKey": "app:any-agents/team", "hidden": true }
```

- `xKey` is the id again. A shorter one may be taken by a type or a collection
  of the space, which refuses the bundle (`409 type.xkey_conflict`).

- It installs nothing where the bundle is already.
- `409 bundle.not_ready`: the space has not arrived on this device. Try again
  every few seconds and do not use the space before.
- `409 space.not_available`: the space cannot be opened on this device now.
  Tell the user, and try again when they ask or the tool starts again.
- `403 space.read_only`: the key may write, but the user only reads in this
  space. Use it like one you only read.
- Leave the root a created one, without `derived`: a derived bundle can never
  be removed, and a space picked by mistake would keep the mark. `DELETE
  /v1/spaces/bafz…/bundles/app:any-agents%2Fteam` takes it away.
- **Put private data into a space only when `shared` is `false`.** When it is
  `true`, somebody else is there, so ask your user first: any member who can
  write there may have marked the space, and with `allSpaces` it serves the use
  without having been chosen for it. While the server does not know, `shared`
  is absent: read `GET /v1/keys/me` again every few seconds.
- If several spaces serve a use that needs one, let the user pick.

**To ask for more spaces later**, send the same request with your key in
`Authorization`; `app` must be the app of the key (`403 token.forbidden`).
The user is asked again.
The reply to the collect then has no `key`: the one you have goes on, with
its streams. If the user picks a space that the key already has, the new
access replaces the old; the rest of what the key opens stays. After a denial
it is as it was. A key with full access has nothing to add: a request with
it, or with an app token, asks for a new key like one without a token.

`POST /v1/key-requests` also answers `401 auth.required` or `503
auth.login_pending` while no account is open (try again later), `429
key_request.too_many` while 5 requests wait for an answer, `400
request.invalid_field` for a bad slug, bundle or access, and `403
request.from_web_page` to any call with an `Origin` header. It ignores fields
it does not know.

### The answer for each use

`wanted` has an entry for each `bundle` the tool has asked for with this key,
sorted by the bundle's id. `GET /v1/keys/me` gives it too, as of now.

| `state` | Meaning | What the tool does |
|---|---|---|
| `approved` | the listed spaces of the key serve this use | uses them. `access` is what the user gave, which may be less than was asked |
| `not_approved` | a space of the account carries the bundle, and the user has not given it to the key for this use | says so, and can ask for more spaces. It creates a space only when the user asks for that |
| `none` | no space of the account carries the bundle | if it needs a space for this use, creates one (`POST /v1/spaces`), which joins the key, and installs the bundle there |
| `syncing` | no such space is known, but this device has not seen all of them yet | creates nothing, tells the user and asks `GET /v1/keys/me` again every few seconds |

So a tool that is set up again, or on another device, finds the spaces it
has marked and makes no second ones. A space is named only when the key opens
it: `not_approved` does not say which one it is.

**`none` speaks of the mark only.** A tool that has spaces it never marked
installs its bundles in them before it asks: `POST /v1/spaces/:spaceId/bundles`
takes them from any caller that may write there, on a server that does not
require tokens without a key too. Otherwise the user picks these spaces in the
answer, or the tool gets `none` and makes second ones.

**The user's choice decides which spaces serve a use.** A space the user
chose for one or more uses serves exactly those, whatever bundles it carries.
A space chosen for none, because the tool created it, got it without a use or
has all spaces, serves the uses whose bundle it carries. Taking a space away
from the key (`PUT /v1/keys/:id`) also forgets what it was chosen for.

**When `none` is certain.** The server looks into the active spaces of the
account. It answers `none` when it has the list of spaces and the bundles of
each, one-to-one spaces and bao's aside: a mark there counts, but `none` does
not wait for them.

- On an account with one device (`23-devices.md`) it has them once they are
  here, with a network or without. So a new user without a network can start.
- With more devices, a sync node or a direct peer must have confirmed them
  since the server started, because another device may have marked a space.
  That takes up to a minute or so after a start. Without a network, or while
  one of the spaces cannot be opened or synced, it stays `syncing`.

The user can end the wait: with a space chosen for the use, the answer is
`approved`. Two devices set up at the same moment can still create a space
each.

### For the app that shows the request

Both calls are the owner's (§ Owner's operations).

```json
// GET /v1/key-requests
{ "requests": [
  { "id": "7d1c…", "code": "K7P4QX", "app": "any-agents", "name": "Any Agents",
    "wanted": [
      { "bundle": "app:any-agents/private", "title": "Memories and sessions", "access": "write" },
      { "bundle": "app:any-agents/team", "title": "Shared with your team", "access": "write" } ],
    "createdAt": "2026-01-01T10:00:00Z", "expiresAt": "2026-01-01T10:05:00Z" } ],
  "spaces": [
    { "spaceId": "bafy…", "name": "Agents", "shared": false, "bundles": [ "app:any-agents/private" ] },
    { "spaceId": "bafz…", "name": "Team", "shared": true, "bundles": [] } ],
  "syncing": false }

// PUT /v1/key-requests/7d1c… → 204
{ "decision": "allow",
  "spaces": [
    { "spaceId": "bafy…", "access": "write", "bundles": [ "app:any-agents/private" ] },
    { "spaceId": "bafz…", "access": "write", "bundles": [ "app:any-agents/team" ] } ] }
// or
{ "decision": "deny" }
```

- `requests` has those that wait for an answer, oldest first. Subscribe
  to `key_request.created` first (`21-events.md`), then read the list after
  every `ready` and on each event: the bus replays nothing. The event is on
  this device's bus, carries nothing, and any app with full access can send
  one: only the list tells what is asked.
- `keyId` is there when a tool asks for more spaces for the key it has.
  `GET /v1/keys` has that key and what it opens now.
- **`name`, `app` and `title` are the tool's own words**, and nobody has
  verified them. Show the name, say that it is not verified, and show the
  code to compare. All three are plain text without control characters: at
  most 100 characters each, and at most 10 uses.
- **`spaces` has the spaces to choose from**: the active ones of the account,
  empty when no request waits. `bundles` has the marks of all apps in it,
  `app:<slug>/<use>`. **Select a space for a use when its `bundles` has the
  `bundle` of the use and `shared` is `false`**; the user can change every
  choice. In a shared space another member may have set the mark.
- `shared` says whether somebody else is in the space, as of the last sync. It
  is absent while the server does not know, so do not show that as "only you".
- List the spaces with a mark of the asking `app` first and say why: a tool
  that calls itself by this slug has used them before. Show which are `shared`,
  and which carry other marks of the app. Never select "all spaces" for the
  user.
- `syncing: true`: this device has not seen all spaces and marks yet. Say so,
  and read the list again every few seconds while the window is open. A space
  it could not read yet is in the list without marks and without `shared`; a
  one-to-one space is always `shared`.
- **Only the answer counts**, not what was asked. `spaces` and `allSpaces`
  are as in § Keys, and `bundles` says which of the uses a space is for:
  none, one or several, in one entry per space. What the tool is told then is
  in § The answer for each use.
- An answer without any space is fine. The key then opens the spaces the tool
  creates with it.
- For a key that exists, an entry replaces its access to that space and
  `allSpaces` its access to all; the rest of what the key opens stays.
- A space must be an active one of the account: `404 space.not_found` for a
  deleted one too.
- `404 key_request.not_found`: the request is over or was answered elsewhere.
  Close the window.

A request ends 5 minutes after it was made, answered or not, when the
account closes, and when the key it was made with is revoked. Nothing of it
is stored. The key is made when the tool collects it, so an allowed request
that nobody collects leaves none.

## The server token

A standalone server has no host to hold a credential, so it makes its own
on every start and leaves it in a file for its user:

```
<root>/server-<ip>-<port>.token        # server-127.0.0.1-2046.token
```

The CLI reads the file when there is one and sends the token, so `any
<cmd>` works the same with tokens required.

- **One file per address.** Two servers can share a data root with
  different accounts. The name carries the address the server is bound to,
  so a client reads the token of the very server it is about to call. In
  an IPv6 address `:` is written `_`. When an embedded server moves to
  another port (`02-server.md` § Embedded listener and device state), its
  token stays, and so does the file under the first address.
- **Written before the first request is served**, with or without an
  account, over a file that is there.
- **Only the user can read it**, like `wallet.key`: mode 0600 on Linux and
  macOS. Windows has no such mode; there the rights of the data dir decide
  who reads both files, so do not put it in a shared folder.
- **Removed when a clean shutdown starts.** A killed server leaves its
  file. The next server on that address in that root replaces it, or, when
  it is a managed one, removes it.
- **Never written on a managed server.**

For a server addressed by name (`--addr localhost:2046`), for one whose
data dir is not the CLI's and for a managed one, pass a token with
`ANY_TOKEN` or `--api-token`; it wins over the file.

## Requiring tokens

Off by default. On with this in the config file:

```yaml
auth:
  requireTokens: true
```

or with `ANY_AUTH_REQUIRE_TOKENS=true`, `embedded.Options.RequireTokens`,
or the `requireTokens` field/argument of `Mobile.startWithTokens`,
`Mobile.startWithOptions`, `AnyLibStartWithTokens`, and
`AnyLibStartWithOptions`. It is fixed for the life of the process.

**On a standalone server, look through `any key list` first** and revoke what
you don't know: while tokens are optional, any program on the machine can
create a key there, or allow its own request.

With tokens required:

- **A call without a token answers `401 token.invalid`**, on every route
  but `GET /v1/health`, `POST /v1/key-requests` and `POST
  /v1/key-requests/:id/collect`, those outside `/v1` included: `/debug/pprof/*`
  takes a token. The owner's operations of a managed server take the
  control token instead (`403 control.forbidden`).
- **`/ui` is not served.** A page loaded by address cannot send a header.
- **An `<img>` or a `<video>` needs a file link** (§ File links). On a
  standalone server there are none, so a client fetches the bytes itself.
- **A foreign `Host` answers `403 request.foreign_host`.** The host must be
  `localhost` or a loopback IP, on any port. This stops a web page whose
  own domain resolves to `127.0.0.1`: it is same-origin with itself, so
  CORS does not. The Android emulator's `10.0.2.2` is refused too; forward
  the port instead (`adb reverse`). Seventeen routes refuse it while tokens
  are optional too — `POST /v1/tokens`, `POST /v1/keys`, `PUT /v1/keys/:id`,
  `PUT /v1/key-requests/:id`, `POST /v1/auth/derive`, all seven
  `/v1/auth/pair*` routes, and all five `/v1/devices/pair*` routes — because
  a key, seed or pairing grant made then would still work later.
- **`GET /v1/health` without a token tells only this much**, enough to find
  the server and learn that it wants a token:

```json
{ "status": "ok", "version": "any v0.7.3 (…)", "tokensRequired": true }
```

`tokensRequired` is in every health reply, `false` when the setting is
off. A server without the field has no tokens.

## The check

With tokens required, the `Host` check comes first, ahead of CORS. While they
are optional, only the seventeen routes listed in the foreign-`Host` bullet
above have it, after the check of the token. One middleware does the rest. It runs after routing and ahead of the
engine gate, and it goes by one table: `routeAccessRules` in
`internal/server/route_access.go` holds a rule for every route, in `/v1`
and outside it. **A new route needs its rule there**; a test fails without
one, and the server answers the route like a path that does not exist,
whoever calls.

A token is checked once, when the call comes in. The space is the one of
the path. Where only the body names it (catalog setup), and where a key
gets a part of a reply, the handler asks the key the table let through
(`limitedKey`).

A path or a method no route takes answers `404`, without a token too.
CORS preflights carry no credentials and are answered before the check;
`Authorization` is an allowed header for the origins of the allowlist
(`03-api.md` § Middleware).

| Answer | When |
|---|---|
| `401 token.invalid` | an account is open and the token is malformed, unknown or ended, or the signature of a file link is wrong; or none was sent where one is needed |
| `403 token.forbidden` | the token is valid and does not open this route, this space or this field |
| `403 control.forbidden` | managed: the control token is missing or wrong |
| `401 auth.required` | no account is open: the call needs one, or it carries a token the server does not know, or a file link |
| `403 request.foreign_host` | `Host` names another machine, and tokens are required or the call is one of the seventeen routes listed in the foreign-`Host` bullet above |
| `403 request.from_web_page` | a request for a key with an `Origin` header |

## What it does not do

- It is no protection from a program that runs as the same user and goes
  for the files: such a program can read the server token, and the data
  dir, which is not encrypted.
- There is no TLS and no remote access. A token crosses loopback only.
- Every app token opens the same routes, and a change is not marked with
  the name of the token or the key that made it.
