# Local auth

Who may call the server on this machine. The server listens on loopback
only, so every caller is a program on the same machine; a token says
which of them may call it, a key also says which spaces it may see, and
the owner's credential says who may operate it.

By default the token is optional: a call without one is served, but for
the owner's operations of a managed server. With tokens required, every
call but `GET /v1/health` needs a credential (§ Requiring tokens). Either way
**a token that is sent is checked**: a wrong one is refused, never treated
as no token.

## Credentials

| Credential | Sent as | Opens |
|---|---|---|
| none | — | while tokens are optional: everything, but for the owner's operations of a managed server; once they are required: `GET /v1/health` |
| app token | `Authorization: Bearer <token>` | everything but the owner's operations |
| key | `Authorization: Bearer <key>` | the spaces the user chose (§ Keys) |
| server token, standalone server only | `Authorization: Bearer <token>` | everything |
| control token, managed server only | `X-Any-Control-Token: <token>` | the owner's operations, and nothing else |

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
| open, switch or sign out the account | `POST` / `DELETE /v1/auth` |
| end a login that waits for its first sync | `DELETE /v1/auth/login` |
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

The reply is the only place `key` ever appears. The CLI form is `any key
create`, `list`, `change` and `revoke` (`01-cli.md`).

| Field | |
|---|---|
| `name` | required, may change. Nothing verifies it |
| `app` | the slug of the tool: lowercase letters, digits and `-`, at most 64 characters. A bad one is refused, not fixed. It never changes. Not `any`, `any-ui` or `bao`; absent on a key that belongs to no app |
| `spaces` | `[{spaceId, access}]`, `access` is `read` or `write`; `write` includes `read` |
| `allSpaces` | `read` or `write`: every space, the ones to come too, bao's included. An entry in `spaces` wins over it |
| `fullAccess` | opens what an app token opens. Stands alone |

A key may start with no space at all and create its own. The tech space is
never one of a key's spaces, with `allSpaces` neither.

`PUT /v1/keys/:id` replaces the name and all the access. `GET /v1/keys/me`
tells a tool what its own key opens, and an app token `{"fullAccess":
true}`. `lastUsedAt` is saved every few minutes and when the account
closes, so a crash can lose the last of it.

### What a key without full access opens

| | |
|---|---|
| in its spaces | the objects, types, collections, files, chats, search, history and bundles; reading the members |
| `POST /v1/catalog/:usecaseId/setup` | into a space it writes |
| `GET /v1/spaces` | lists its spaces only |
| `GET /v1/spaces`, `GET /v1/spaces/:spaceId` | without `push`, `settings` and `anySpaceType`; `parentSpaceId` only when that is one of its spaces |
| `POST /v1/spaces` | an ordinary space: no `parentSpaceId`, no `anySpaceType`, `spaceType` absent or `any.space`. The space joins the key, to read and write |
| `PUT /v1/devices/me` | sets `apps.<its own app>`, and nothing else |
| `GET /v1/account`, `/v1/catalog`, `/v1/openapi.json`, `/v1/keys/me` | as they are |

Everything else answers `403 token.forbidden`: another space, a write with
a key that reads, and what spans spaces or the account, such as events,
processes, identities, push, the local store and `spaces/query`. So do
changing members, invites, guest keys, a space's settings and deleting a
space.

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
  revoked, or it belongs to another account. The tool stops and asks the
  user for a new one.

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
  another port (`02-server.md` § Embedded listener and device state), it
  keeps its token and renames the file.
- **Written before the first request is served**, with or without an
  account, over a file that is there.
- **Only the user can read it**, like `wallet.key`: mode 0600 on Linux and
  macOS. Windows has no such mode; there the rights of the data dir decide
  who reads both files, so do not put it in a shared folder.
- **Removed when a clean shutdown starts.** A killed server leaves its
  file. The next standalone server on that address in that root replaces
  it; any other server there refuses the token, and once that server has
  an account open the CLI's error names the file, to be deleted.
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
or the `requireTokens` argument of `Mobile.startWithTokens` and
`AnyLibStartWithTokens`. It is fixed for the life of the process. With it
on:

- **A call without a token answers `401 token.invalid`**, on every route
  but `GET /v1/health`, those outside `/v1` included: `/debug/pprof/*`
  takes a token. The owner's operations of a managed server take the
  control token instead (`403 control.forbidden`).
- **`/ui` is not served.** A page loaded by address cannot send a header.
  The same goes for a file: an `<img>` or `<video>` that points at the
  server is refused, so a client fetches the bytes itself.
- **A foreign `Host` answers `403 request.foreign_host`.** The host must be
  `localhost` or a loopback IP, on any port. This stops a web page whose
  own domain resolves to `127.0.0.1`: it is same-origin with itself, so
  CORS does not. The Android emulator's `10.0.2.2` is refused too; forward
  the port instead (`adb reverse`).
- **`GET /v1/health` without a token tells only this much**, enough to find
  the server and learn that it wants a token:

```json
{ "status": "ok", "version": "any v0.7.3 (…)", "tokensRequired": true }
```

`tokensRequired` is in every health reply, `false` when the setting is
off. A server without the field has no tokens.

## The check

One middleware does all of the above. It runs after routing and ahead of
the engine gate, and it goes by one table: `routeAccessRules` in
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
| `401 token.invalid` | an account is open and the token is malformed, unknown or ended; or none was sent where one is needed |
| `403 token.forbidden` | the token is valid and does not open this route, this space or this field |
| `403 control.forbidden` | managed: the control token is missing or wrong |
| `401 auth.required` | no account is open: the call needs one, or it carries a token the server does not know |
| `403 request.foreign_host` | tokens are required and `Host` names another machine |

## What it does not do

- It is no protection from a program that runs as the same user and goes
  for the files: such a program can read the server token, and the data
  dir, which is not encrypted.
- There is no TLS and no remote access. A token crosses loopback only.
- Every app token opens the same routes, and a change is not marked with
  the name of the token or the key that made it.
