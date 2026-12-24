# Local auth

Who may call the server on this machine. The server listens on loopback
only, so every caller is a program on the same machine; a token says
which of them may call it, and the owner's credential says who may
operate it.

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
| server token, standalone server only | `Authorization: Bearer <token>` | everything |
| control token, managed server only | `X-Any-Control-Token: <token>` | the owner's operations, and nothing else |

A token is 32 random bytes in hex, an opaque string to the client. The
server keeps the SHA-256 of app tokens and of the server token, in
memory. No token appears in a log, an error or the debug output.

On a managed server the control token opens the owner's operations only:
a host that also reads and writes data creates an app token for that. A
request can carry both headers. A wrong app token is refused on every
route; the control header is read on the owner's operations and ignored
elsewhere, so there a wrong one changes nothing.

## Owner's operations

No app token ever opens them, whether or not tokens are required.

| Operation | Route |
|---|---|
| create an app token | `POST /v1/tokens` |
| open, switch or sign out the account | `POST` / `DELETE /v1/auth` |
| end a login that waits for its first sync | `DELETE /v1/auth/login` |
| delete the account, or revert that | `POST` / `DELETE /v1/account/deletion` |
| switch local discovery | `PUT /v1/local-discovery` |
| stop the server | `POST /v1/shutdown` |

**Managed**: without the right control token they answer `403
control.forbidden`, whether or not tokens are required, and ahead of a
body of the wrong type (`415`) and a missing account (`401
auth.required`). A wrong app token beside it (`401 token.invalid`), a body
declared over the limit (`413`) and, with tokens required, a foreign `Host`
are refused first.

**Standalone**: with a token of an app they answer `403 token.forbidden`.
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
`closed{reason: deauthorized}` like all others of the account, and its next
call answers `401 token.invalid`. `POST /v1/account/deletion` only schedules
the deletion and leaves the account open, so tied tokens live on until the
logout.

Every token ends with the server. What `401 token.invalid` asks for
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
a sign-in screen. That one is `401 auth.required`: the token is fine and
no account is open.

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
  it; any other server there refuses the token, and the CLI's error names
  the file, to be deleted.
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
the engine gate, so a token is judged before `401 auth.required`, and it
goes by one table: `routeAccessRules` in
`internal/server/route_access.go` holds a rule for every route, in `/v1`
and outside it. **A new route needs its rule there**; a test fails without
one, and the server answers the route like a path that does not exist,
whoever calls.

A token is checked once, when the call comes in.

A path or a method no route takes answers `404`, without a token too.
CORS preflights carry no credentials and are answered before the check;
`Authorization` is an allowed header for the origins of the allowlist
(`03-api.md` § Middleware).

| Answer | When |
|---|---|
| `401 token.invalid` | the token is malformed, unknown or ended; or none was sent where one is needed |
| `403 token.forbidden` | the token is valid and does not open this route |
| `403 control.forbidden` | managed: the control token is missing or wrong |
| `401 auth.required` | the caller may call; no account is open |
| `403 request.foreign_host` | tokens are required and `Host` names another machine |

## What it does not do

- It is no protection from a program that runs as the same user and goes
  for the files: such a program can read the server token, and the data
  dir, which is not encrypted.
- There is no TLS and no remote access. A token crosses loopback only.
- It tells callers apart from strangers, not from each other: every app
  token opens the same routes, and a change is not marked with the name of
  the token that made it.
