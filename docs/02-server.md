# Server

## HTTP framework

**[`github.com/labstack/echo`](https://echo.labstack.com/)** (v4). No
other router.

Routes group per SDK section with `echo.Group`:

```
e := echo.New()
v1 := e.Group("/v1")
v1.GET("/health", ...)
spaces := v1.Group("/spaces")
spaces.POST("", ...)
spaces.GET("", ...)
spaces.GET("/:spaceId", ...)
// ...
```

Every API route lives under `/v1`, health and shutdown included; the
next iteration bumps the prefix instead of breaking paths. The `/ui`
debug harness (`webUI.enabled`, `05-config.md`) and `/debug/pprof` are
the routes outside it.

## Command

```
any run [--config PATH] [--data-dir DIR] [--mode standalone|managed]
        [--account ID] [--wallet PATH] [--addr HOST:PORT] [--log-level LEVEL]
```

Foreground process. Stops on Ctrl-C (SIGINT), `any stop` (a signal —
see § Shutdown) or, on a managed server, its host's `POST
/v1/shutdown`. No self-daemonization, no `--detach` — run under a
terminal, `tmux`, `systemd --user`, `nohup`, whatever the operator
prefers.

## Modes

`mode` (`--mode`, `ANY_MODE`, config `mode:`, `embedded.Options.Mode`)
declares **who owns this server**, and key custody, account selection,
logout and shutdown rights follow from it:

|                    | `standalone` (default)                  | `managed`                                              |
|--------------------|-----------------------------------------|--------------------------------------------------------|
| Owner              | the user (terminal, `any stop`)         | the spawning host (desktop shell, mobile app)          |
| Account key        | `wallet.key` on disk, optional passkey  | never on disk — the host supplies it on every boot     |
| Account choice     | resolved from disk (§ Startup)          | stated by the host over `POST /v1/auth`, every boot    |
| Logout / switch    | refused                                 | `DELETE /v1/auth`, `POST /v1/auth {…, replace: true}`  |
| `POST /v1/shutdown`| refused (`403 shutdown.not_managed`)    | allowed, control-token gated                           |

Mode is fixed at launch and **unreachable over HTTP** — that is what
makes the standalone refusals enforceable rather than advisory. A
managed server refuses the standalone-only inputs (`account` /
`--account` / `ANY_ACCOUNT`, `auth.walletPath` / `--wallet`) at config
load. Clients never branch on the mode
string: `GET /v1/auth` reports the operations the server accepts as
`capabilities` bits (`03-api.md` § Auth).

**Control token.** A managed server accepts the owner's operations
(`32-local-auth.md` § Owner's operations), sign-in and shutdown among them,
only with the `X-Any-Control-Token` header — otherwise any same-user process
on the loopback could log it into a different account, stop it, or delete
the account from the network. A CLI-spawned managed server mints the
token and prints it as the second line of the stdout handshake
(`CONTROL_TOKEN <hex>`, right after `LISTENING`); only the spawning
parent owns that pipe. An in-process host passes its own through
`embedded.Options.ControlToken` (required in managed). The token is
never logged. It opens these operations and nothing else; the tokens of
the callers are in `32-local-auth.md`. The host also signs its links to files
and avatars with a key made from it (`32-local-auth.md` § File links), so one
that runs the server in-process keeps the same token over a restart.

**Server token.** A standalone server has nobody to hand a credential to,
so it leaves its own token in `<root>/server-<ip>-<port>.token`, which
is protected like `wallet.key` and which the CLI sends (`32-local-auth.md`
§ The server token).

**Device identity is server-cached.** A managed login carries the
account key only; the device key — what the peerId derives from — is
minted once per `(root, account)` at `<root>/<accountId>/device.key`
and reused on every later login, so a host that logs in on every app
launch does not leave a new row in the synced devices registry each
time. Two hosts that must be two devices for one account (an app and
its share extension) use two roots. The cache is never portable.

No migration between the modes: a managed boot never reads a
`wallet.key`, a standalone boot never reads a `device.key`. Data lives
under `<root>/<accountId>/` in both, so the same account reached under
either custody finds its existing SDK state; the legacy flat-root
account is standalone-only — a managed login with its phrase lands in
`<root>/<id>/` fresh, with a new peerId, and re-syncs from the network.

## Startup

1. Load config (file → env var overrides → flags). See `05-config.md`.
   Resolve the nodeconf once and keep its bytes for the process: every
   engine the process boots joins that network, and `GET /v1/health`
   reports its `networkId` from the start. A conf that is unreadable,
   isn't YAML or names no `networkId` fails startup; the rest of it is
   checked when the SDK opens.
2. **Managed**: skip account resolution entirely — start unauthorized
   (step 4) and wait for the host's `POST /v1/auth`.
   **Standalone**: resolve the data-dir ROOT (default `~/.any/`) and
   pick the account to boot (`internal/server/identity.go`):
   - `auth.walletPath` / `--wallet` set → that wallet, data flat at the
     root (manual mode). A wallet file that does not exist yet is
     generated.
   - `account:` / `ANY_ACCOUNT` / `--account` set → `<root>/<id>/` if
     present, else the root `wallet.key` (the derived id must match,
     verified after opening), else `any run` exits with an error.
   - No selector: a root `wallet.key` (legacy flat layout) is the
     default account; else a sole `<root>/<id>/` dir; else **no
     account** (none, or several).

   The embedded usecase catalog is validated next; a broken catalog
   refuses to start (`28-well-known-bundles.md` § Validation).
3. With an account: boot its engine — take the instance lock in the
   account dir, open the wallet, derive the account id, open the SDK
   and the indexer — before the listener binds, so boot failures
   surface immediately. A search index this build refuses is removed
   and rebuilt by the boot itself (`13-index.md`); other index open
   failures fail the boot. An `sdk.db` in an older on-disk format is
   copied onto the current one in this step (§ Data dir layout), so
   that boot takes as long as the copy. Outside the `--wallet` path
   `run` never generates a wallet; create accounts with `any init` or
   over HTTP.
   SDK `Open` returns after local wiring only: eager space loading and
   offline catch-up replay run on one SDK-owned serial background pass,
   so the server serves as soon as the listener binds. Until a space's
   turn in the pass, reads against it serve the pre-offline state.
   `GET /v1/health` reports the pass via `bootstrapping` (see § Health);
   per-space convergence stays on `/sync-status`.
   The search indexer has a background bootstrap of its own, not covered
   by `bootstrapping`: it discovers spaces, opens each on a goroutine of
   its own and aligns its persisted cursor (`13-index.md` § Phase 2).
   Until a space's worker is up, searches read its index as it stood at
   shutdown.
   SDK `Open` checks the account's **CRDT version mark** first: the tech
   space records the newest data-model version any release wrote the
   account with, and a mark above this server's SDK refuses the boot
   (`any run` exits with the reason; over HTTP `409
   sdk.crdt_version_newer`) so an older release never writes into data
   shaped by rules it does not know. A lower or absent mark is raised
   to this release's version.
   Before that, the **network pin**: the network is a per-process
   setting (`05-config.md`), but an account's data only makes sense on
   the any-sync network that wrote it. The account dir records that
   network's id in `network.json` on the first boot, and a server
   configured for another network refuses the account before touching
   its dir (`any run` exits naming both ids; over HTTP `409
   auth.network_mismatch`) — a managed `replace` switch checks it before
   tearing the running account down. Keep one data root per network.
   An account dir without a pin — new, or from before pins — adopts the
   network it next boots with. If that was the wrong network, or the pin
   is unreadable (`500 auth.network_pin_corrupt`, never rewritten from
   config), remove `network.json` and start the server on the account's
   network.
   **A login waits for the account's first sync.** Creating an account
   and logging in to one are different paths. A created account
   (`any init`, `POST /v1/auth {}`) is open at once, with no network.
   Logging in with a phrase or `accountKey` on a device that holds nothing
   of the account (`any init --mnemonic`, `POST /v1/auth {mnemonic|accountKey}`,
   or standalone pairing) writes `login.json` as `pending` in the account dir
   before the keys exist.
   The engine then boots but stays closed: `GET /v1/auth` reads
   `authorized: false` with a `login` object, every guarded route but
   `DELETE /v1/account/deletion` and `POST /v1/account/access-code`
   answers `503 auth.login_pending`, and
   the device registration, push and the indexer are not started (the
   index is opened, and a local embedder may fetch its model
   meanwhile). Once the account's tech space has
   synced from a sync node or from another device of the account
   reached directly, `login.json` says `complete` and the engine
   opens, in that order: an account never opens while the file reads
   `pending`. A pending login survives a restart and waits again, with or
   without a network; a completed one starts at once, offline too.
   `DELETE /v1/auth/login` discards a pending login: the engine is torn
   down and the account dir removed (`03-api.md` § Auth). An
   account dir without `login.json` — created here, or from before the
   file existed — is complete, and a `login.json` that cannot be read
   counts as pending. Local tech-space storage is not the
   signal: the SDK creates it on every first open, so a login cut off
   before its first sync holds storage with nothing synced in it.
4. Without an account: start **unauthorized**. Every `/v1` route except
   `/v1/health`, `/v1/shutdown`, `/v1/openapi.json`, `/v1/auth`,
   `/v1/auth/derive`, `/v1/auth/pair*`, `/v1/tokens` and
   `/v1/local-discovery`
   returns `401 auth.required` until `POST /v1/auth` creates / restores
   / selects an account (or `any auth pair` / `/v1/auth/pair` pairs into
   one) and boots the engine in place (no restart).
   See `03-api.md` § Auth and `33-pairing.md`.
5. Bind HTTP listener on `127.0.0.1:<port>` (default `2046`). A
   standalone server writes its token file for that address. Print
   `LISTENING <addr>` (and, managed with a minted token,
   `CONTROL_TOKEN <hex>`) on stdout; record the address in the
   account dir's `server.addr` once an engine is up.
6. Serve.

The **engine** — the instance lock, the SDK, the indexer, the push
service and every goroutine and stream working against them — is
separable from the listener: a managed server tears it down in place on
`DELETE /v1/auth` and replaces it on a `replace` switch, returning to
step 4 without a restart (`03-api.md` § Auth). Every request and
stream runs inside an engine gate; a teardown flips the server
unauthorized, cancels the engine's context (streams end with
`closed{reason: deauthorized}`; every gated response gets 1s more to
write, so a client that stopped reading cannot hold the drain), drains
the gate (10s bound), joins the
engine's goroutines, drops the account-bound in-memory state, closes
the resources and clears the fields — so a later boot in the same
process is the same code path as the first.

Opening the SDK also auto-starts the **one-to-one inbox notifier**
(`anysyncsdk.Open` → `StartOneToOneInbox`): when a coordinator is
configured it watches the coordinator inbox for incoming 1-1 (direct)
space requests and surfaces each as a `one_to_one_pending` row in the
space list — no server-side wiring or config knob. With no coordinator
the notifier is simply off and incoming 1-1s arrive only via the
out-of-band `POST /v1/spaces/one-to-one/register-incoming` path. See
`03-api.md` § Spaces and the SDK's
[`docs/13-one-to-one-spaces.md`](https://github.com/anyproto/any-sync-sdk/blob/main/docs/13-one-to-one-spaces.md).

## Listen address

- **Default**: `127.0.0.1:2046`. Plain HTTP, no TLS; who may call is
  `32-local-auth.md`.
- **Ephemeral port**: `--addr 127.0.0.1:0` asks the kernel for a free port.
  The server prints `LISTENING <resolved-addr>` as a plain stdout line
  before serving — a machine-parseable contract the any-ui desktop shell
  uses as its port handshake + readiness gate; a managed server with a
  minted control token follows it with `CONTROL_TOKEN <hex>` (§ Modes),
  which gates the shell's auth and graceful-quit calls. Do not change
  either line's shape. The address is also recorded in the account
  dir's `server.addr`, which the CLI reads when `--addr` is not given.
- **Configurable**: `listen.addr` in config or `--addr host:port` flag.
- The server refuses to bind anything other than a loopback IP literal:
  `--addr 0.0.0.0:2046` (or a host name, `localhost` included) exits
  with "remote access is not supported in v1".

### Embedded listener and device state

In-process embedded hosts (`internal/embedded`, `any.aar`,
`any.xcframework`) wrap the TCP listener so a mobile suspension that
kills the app's sockets does not require restarting the engine. CLI
servers (`any run`) use a plain listener and exit if it fails.

Hosts report lifecycle transitions with `SetDeviceState(state)` (`0`
background, `1` foreground), returning `{code, address,
listenerGeneration, message}` (`code` `8` = not running, `9` = listen
failed):

- **Listener check and replacement.** Every call, in either state,
  dials the bound loopback address and confirms that this server's
  `Accept` received the connection (a 1 s limit with at least 50 ms
  reserved for the accept wait so a busy wake or another process on the
  port is handled accurately). The call normally finishes in
  milliseconds, can take about a second in rare cases (such as when
  another process took the old port), and belongs off the main thread.
  A healthy listener stays untouched. A dead listener is closed first,
  rebound on the same port with short retries, and falls back to an
  ephemeral loopback port if the port is taken. The HTTP server,
  engine, account, every token, and streams on live connections stay
  intact. `listenerGeneration` starts at `1` on `Start` and increments
  on each replacement; `Address()` and `<account-dir>/server.addr`
  follow the replacement. If binding fails, `SetDeviceState` returns
  code `9` while keeping the engine running so the next call can retry.
- **SDK state and pool flush.** Each call forwards the state and
  whether the listener was dead to `SDK.SetDeviceState` before
  returning, flushing dead network connections synchronously when due
  and pausing P2P transports (mDNS, global P2P connector, iroh) after
  a 3 s grace in background while keeping loopback HTTP open. A state
  reported before `Start` or between `Stop` and `Start` answers code
  `8` and is remembered for the next `Start`; with no engine booted
  yet, during a boot, while a login waits for its first sync, or across
  an account switch, the server remembers the latest state and applies
  it to the engine's SDK without overwriting a newer call.
- **Non-blocking stop.** `Stop` and `StopNow` never wait for an
  in-progress `SetDeviceState` or rebind.

## Shutdown

Session and lifetime are separate axes: `POST`/`DELETE /v1/auth` change
which account the server serves, the entries below end the process.
One teardown core — remove the server token file, tear the engine down
(streams get their terminal frame, in-flight requests drain, 10s bound),
close the listener, exit 0 — and three entry points, gated by ownership
(§ Modes):

| Entry                        | standalone                       | managed                          |
|------------------------------|----------------------------------|----------------------------------|
| `SIGINT` / `SIGTERM`         | yes                              | yes                              |
| `POST /v1/shutdown`          | `403 shutdown.not_managed`       | yes, needs the control token     |
| `embedded.Stop` / `StopNow`  | yes — the in-process host owns the process in both modes | yes                |

`any stop` sends no HTTP: it finds the server serving the data dir's
account by its **held** instance lock (`FindRunning` — proof of life,
never `server.pid` alone), sends it `SIGTERM` and waits for the lock to
be released. That works against a wedged server and one on an unknown
ephemeral port, and it needs no token; a managed server can be stopped
the same way. An unauthorized standalone server holds no account lock
yet — stop it with Ctrl-C. Windows has no signal to send; there `any
stop` errors and stopping is the host's job.

`POST /v1/shutdown` stays outside the auth guard so an unauthorized
managed server is still stoppable by its host. After the graceful
timeout, in-flight requests are aborted and the process exits with 0.
On an embedded server, after the server ends by itself, `Address()` is
empty and `Start` works again.

## Single-instance lock

When the account's engine boots, the server takes an exclusive OS file
lock on `<account-dir>/server.lock` (the root itself for the legacy flat
layout) — `flock(2)` on unix, `LockFileEx` on Windows. A held lock fails
the boot with a clear message: `409 auth.account_in_use` when it happens
via `POST /v1/auth`. The same answer covers a request that outlived the
previous engine's teardown in this process, a stop and start of the
server by its host included: that account boots again once the request
has left and the engine's resources are closed. This refusal does not
depend on the OS lock, so the mobile build gives it too.

The kernel releases the lock when the holder exits by any means, so
there is nothing stale to reclaim — a crashed server blocks nobody, and
normal release or crashes leave `server.lock` and `server.pid` on disk
(only an aborted first boot of a newly created account dir — before
releasing the lock on unix, or right after releasing it on Windows — and
`DELETE /v1/auth/login` removing a waiting login's dir remove them). `server.lock`
itself is empty; the holder's pid goes in `<account-dir>/server.pid`
right after acquiring, purely to name it in the error
(`details.pid` — best-effort, and absent if that file is unreadable),
and its bound address in `<account-dir>/server.addr` once the listener
is up. Treat both as labels, never as proof a server is running: the
CLI (`any stop`, `--addr` discovery) probes the lock itself and reads
the files only for the holder it found.

One lock per ACCOUNT: two servers may share a root as long as they
serve different accounts (on different ports). An unauthorized server
holds no lock until it boots an account; a managed server releases it
on `DELETE /v1/auth` and takes the next account's on a switch. A
build with `-tags mobile` (the iOS xcframework: one in-process
instance) takes no lock.

## Data dir layout

`dataDir` is a ROOT that can hold several accounts:

```
<root>/                          # dataDir, default ~/.any
├── config.yaml                  # optional, if not passed via --config
├── models/                      # shared embedder model cache (all accounts)
├── server-<ip>-<port>.token     # standalone: a running server's own token (0600)
├── wallet.key                   # LEGACY flat layout = the DEFAULT account;
├── server.lock  server.pid      #   its files and data sit directly at the
├── server.addr                  #   root, same names as in an account dir
├── sdk/  files/  index/
└── <accountId>/                 # one dir per account
    ├── wallet.key               # STANDALONE: auth.FileProvider wallet (mode 0600);
    │                            #   holds either mnemonic + deviceKey or a paired 32-byte
    │                            #   account seed + deviceKey (upgraded in place on mnemonic login)
    ├── device.key               # MANAGED: cached device key (mode 0600, minted
    │                            #   once, never portable — § Modes); the account
    │                            #   key is never written
    ├── network.json             # id of the any-sync network this account's data
    │                            #   belongs to — written on first boot; another
    │                            #   network refuses the boot (§ Startup)
    ├── login.json               # only for an account logged in on this device:
    │                            #   pending until its first sync, then complete
    │                            #   (§ Startup); absent = complete
    ├── server.lock              # per-account single-instance lock (OS file lock)
    ├── server.pid               # holder's pid, for error messages only
    ├── server.addr              # holder's bound address — CLI convenience only
    ├── push-token.json          # this device's push token (when push is active)
    ├── sdk/                     # any-store DB(s) — owned by the SDK; sdk.db ALSO
    │                            #   holds the local store's l_* collections and
    │                            #   the keys of outside tools (auth_keys)
    ├── files/                   # file content (one CARv2 per rootCid) — owned
    │                            #   by the SDK (files v2, docs/17-files.md)
    └── index/                   # local search index (index.db, dirty sentinel index.db.lock) — owned by the indexer
```

**Upgrading is one-way.** An `sdk/sdk.db` in an on-disk format older
than the one the pinned any-store writes is replaced by a copy in that
format before anything reads it. The copy needs room for a second
`sdk.db`, and nothing else may open `sdk.db` during that boot: a tool
that has it open stays on the replaced file. When the copy cannot be
made or put in place (no room, a local-store index that does not build
again) the old file stays and the next boot tries again. An
`index/index.db` in a format older than the indexer reads is removed
and rebuilt (`13-index.md`). A build pinned to an any-store that does
not know the newer format refuses a store in it, older ones as damaged;
the file is intact. Keep a copy of the data dir to keep the option to
downgrade.

The SDK's `config.Storage.DataDir` points at `<account-dir>/sdk/`; the
SDK derives `<account-dir>/files/` next to it for file bytes. A durable
file's bytes are a cache (reclaimable via `/v1/files/cache/*` or
per-file offload); a non-durable file's bytes are the ONLY copy —
deleting `files/` by hand loses them.
`sdk/sdk.db` is the SDK's replay cache of the DAGs **plus the local
store** (`docs/26-local-store.md`): the `l_*` collections there are
device-local data with no DAG behind them and no backup. The SDK's
own re-index paths rebuild only CRDT collections and leave them alone,
but removing `sdk/` by hand loses them, with the local-scope values and
the files bookkeeping that live only there, and with the keys of outside
tools (`docs/32-local-auth.md`), stored as hashes (durable files download
again, files not yet durable are gone).
The search index (`docs/13-index.md`) is derived state: removing
`<account-dir>/index/` is safe — its cursors go with it, so the next
boot re-indexes from the change feed's start and re-embeds. The boot
does this itself for an `index.db` it cannot open (schema or
chunk-target mismatch, a configured `index.vector.dim` that contradicts
it, another embedder than the one that built it, an older on-disk
format, or damage met while opening it: a broken header, a failed
integrity check after a crash, or a page that fails its checksum),
leaving `models/` beside it. The
embedder model cache is shared at `<root>/models/` — one ~310MB
download per root, not per account (a model already sitting in
`<account-dir>/index/models/` keeps being used from there).

## Logging

Uses `any-sync/app/logger`. The config's `log` block is applied
globally at startup. Default level `info`; colorized output to stderr.
Each major package pulls a named logger (e.g. `logger.NewNamed("http")`).

HTTP requests log through the same backend — one log stream for the
whole process: one `info` line per request (method, path, status,
duration, request id) under the `http` logger. Request and response
bodies are never logged. A handler error logs at `error`; a recovered
panic logs at `error` with its stack.

## Health

`GET /v1/health` returns:

```json
{
  "status":        "ok",
  "version":       "any v0.1.0 (commit 1a2b3c4, built 2026-04-23T18:00:00Z)",
  "startedAt":     "2026-04-23T18:12:00Z",
  "networkId":     "N83gJpVd9MuNRZAuJLZ7LiMntTThhPc6DtzWWVjb1M3PouVU",
  "account":       "A3...accountId...",
  "bootstrapping": false,
  "crdtVersion": { "supported": 2, "stored": 2, "newer": false },
  "tokensRequired": false
}
```

With tokens required, a call without one gets `status`, `version` and
`tokensRequired` only (`32-local-auth.md` § Requiring tokens).

Does not require SDK state — on an unauthorized server `account` is
`""` and everything else is live. `any status` prints it. While a login
waits for the account's first sync (§ Startup), `account` is `""` too
and a `login` object names the account and the tech space's sync state:
`{"accountId", "sync", "networkPeers", "localPeers", "globalPeers"}`.
A script that restores an account waits for `account` to be set.

`networkId` is the any-sync network this server joins: the `networkId`
of the nodeconf resolved at startup (§ Startup), present authorized or
not. The same account and space ids exist independently on every
network, so two devices listing different spaces for one account
compare this first. The server names no networks — clients map
well-known ids to labels and show any other id shortened:

| `networkId` | Network |
|---|---|
| `N83gJpVd9MuNRZAuJLZ7LiMntTThhPc6DtzWWVjb1M3PouVU` | Anytype production (the embedded default) |
| `N9DU6hLkTAbvcpji3TCKPPd3UQWKGyzUxGmgJEyvhByqAjfD` | Anytype stage |

The test placeholder conf carries the stage id with placeholder nodes,
so a test server reports stage while joining nothing.

`bootstrapping` is `true` while a booted engine's SDK background boot
pass (eager space loading + offline catch-up) is still running: the
server is serving, catch-up happens in the background. `false` when
unauthorized and once the pass completes. Per-space convergence stays
on `/sync-status` — this flag only reports the one-shot boot pass.

`crdtVersion` is the account's CRDT data-model version state (absent
when unauthorized): `supported` is what this server's SDK writes,
`stored` what the account's tech space records, `newer` whether the
stored one is ahead. `newer` flips at runtime when another device on a
newer release raises the mark: the server keeps serving reads and
refuses every synced write with `409 sdk.crdt_version_newer` until it
is upgraded — the signal for a client's account-wide "upgrade required"
state. When a collaborator on a newer release writes into one shared or
1-1 space without this account's own `crdtVersion` moving, only that
space becomes read-only (`SpaceInfo.upgradeRequired: true`, and writes
in that space answer `409 sdk.crdt_version_newer` with `details.scope:
"space"` and `details.spaceId`), while untouched spaces stay writable.

## One server = one account

A process serves one account **at a time**. Two accounts at once → two
`any run` processes on different ports (they may share one data-dir
root — each account dir carries its own instance lock). Switching the
account of a RUNNING server is an ownership right (§ Modes): a managed
server's host switches in place with `POST /v1/auth {…, "replace":
true}` or signs out with `DELETE /v1/auth`; a standalone server refuses
both — stop it and start with `--account <id>`, or let `POST /v1/auth`
pick on an unauthorized one. Serving several accounts from one process
is not supported.
