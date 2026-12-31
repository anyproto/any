---
title: Android
description: Embed the any server inside an Android app process with any.aar — start it on a loopback port, read the bound address, and talk HTTP to it from the app.
order: 60
---
# Android

On Android the server does not run as a separate process — it is a library. `any.aar` is a gomobile binding of the same server; your app starts it in-process, gets a loopback address back, and uses plain HTTP from there.

## Get the artifact

Every release publishes `any.aar` (arm64-v8a) alongside the desktop tarballs, with its sha256 in the release notes. Build it yourself with an Android NDK on the path:

```bash
make build-android            # → dist/android/any.aar
```

Drop it into `app/libs/` and add it as a dependency:

```kotlin
// build.gradle.kts
dependencies {
    implementation(files("libs/any.aar"))
}
```

## The surface

The binding is deliberately flat — top-level functions over strings, plus `StartOptions` and `StartResult`:

| Function | Purpose |
|----------|---------|
| `Mobile.startWithResult(dataDir, listenAddr, nodeconfYAML, pushPeerId, pushAddrs, mode, controlToken) -> StartResult` | Boot the server. Returns once the listener is bound or the boot failed, and never throws: `code` says which. `mode` `""` (or `"standalone"`) boots the account on disk inside the start. `"managed"` makes the app the owner: the account arrives over `POST /v1/auth` on every launch, keys never touch disk, and sign-out / switch / shutdown need `controlToken` (`X-Any-Control-Token`). |
| `Mobile.startWithTokens(…, mode, controlToken, requireTokens) -> StartResult` | `startWithResult` plus `requireTokens`: with `true` only a few public routes answer a call without a [token](../operations/security-model.html#requiring-tokens). A `"managed"` app creates its token with `POST /v1/tokens` and the control token, before signing in; a standalone one reads the server's own from the [data dir](../operations/data-dir.html). |
| `Mobile.startWithOptions(opts: StartOptions) -> StartResult` | Structured start taking a `StartOptions` bag (`dataDir`, `listenAddr`, `nodeconfYAML`, `pushPeerId`, `pushAddrs`, `relayUrls`, `mode`, `controlToken`, `globalP2P`, `requireTokens`). `relayUrls` is a comma-separated list of HTTPS iroh relay URLs (validated up front; invalid URLs return code `5`); `globalP2P` is a tristate (`Mobile.GlobalP2PDefault` = `0`, `Mobile.GlobalP2PEnabled` = `1`, `Mobile.GlobalP2PDisabled` = `-1`). Setting explicit `relayUrls` with `GlobalP2PDisabled` keeps relay-only [device pairing](../auth/pairing.html) enabled on custom/staging networks without starting permanent global P2P. |
| `Mobile.setDeviceState(state) -> StartResult` | Report the app's lifecycle state (`Mobile.DeviceBackground` = `0`, `Mobile.DeviceForeground` = `1`). Checks the loopback listener in either state, replaces it only if dead, updates the SDK device state (flushing hung network dials before returning when due), and returns the live `address` and `listenerGeneration`. Call it off the main thread: in rare cases it can take about a second. Safe when not running (returns code `8` and remembers the state for the next start). |
| `Mobile.address()` | The actually bound `host:port`. Differs from `listenAddr` when you passed `:0`. Empty when not running. |
| `Mobile.stop()` | Graceful shutdown; waits for the server to exit and returns its heap to the OS. Call it off the main thread. Safe when not running. |
| `Mobile.stopNow()` | Hard stop, returns promptly — for a deadline-bounded teardown. |
| `Mobile.trim()` | Returns the heap the server no longer uses to the OS. Blocks for two garbage collections; call it off the main thread. |
| `Mobile.dumpGoroutines(path)` | Writes every goroutine's stack to `path`; throws when the file cannot be written. For a stop that overruns its deadline; needs no listener. |
| `Mobile.version()` | Build-stamped version string. |

`nodeconfYAML` is the network: pass `""` for the production any-sync network embedded in the AAR, or a nodeconf's YAML text to join another one ([Networks](networks.html)). `pushPeerId` / `pushAddrs` (comma-separated) name the push node; empty strings with an empty `nodeconfYAML` select the production push node; with any other `nodeconfYAML` they turn push off ([Push](../notifications/push.html)). The AAR runs the index with no embedder, so `/search` runs `fts` only.

`StartResult` carries `code`, `address` (the bound `host:port` when `code` is `0`), `listenerGeneration` (`1` on start, incremented whenever a dead listener is replaced; `0` on failure), and `message` (the engine's own detail otherwise). The codes are the iOS shim's:

| `code` | Meaning |
|--------|---------|
| `0` | Up. `address` holds the bound host:port and `listenerGeneration` is the current listener generation. |
| `1` | An instance is already running in this process — stop it first. |
| `2` | Bad data dir: empty, or not creatable. |
| `3` | Boot failed. `message` says why. |
| `4` | The boot could not rebuild a search index it refused. Delete the account's index directory (`<dataDir>/<accountId>/index`) and retry — the index is a derived cache, so nothing syncable is lost; "reset local data" is the fallback. |
| `5` | Bad options: an unknown `mode`, `"managed"` without a `controlToken`, a `nodeconfYAML` that isn't YAML or names no `networkId`, an invalid `relayUrls` entry, `globalP2P = 1` without relays, a `nil` `StartOptions` or out-of-range `globalP2P`, or an invalid `state` passed to `Mobile.setDeviceState`. A host bug — never retryable. |
| `6` | The disk is full: the data dir, the account dir or a store could not be written. Free space and retry. A full disk is `6` even when it broke the data dir or an index rebuild. |
| `7` | The account's SDK store has a broken header or a page fails its checksum while opening (in the quick check on a dirty open or a later read). It is never repaired in place: remove `sdk.db` and the files named after it from `<dataDir>/<accountId>/sdk/` (the `accountId` that `POST /v1/auth` returned) and start again. The SDK replays the synced trees into a fresh store; what lived only in `sdk.db` is lost: the local store, local-scope values and the files bookkeeping (durable files download again, files not yet durable are gone). |
| `8` | Not running: `Mobile.setDeviceState` found no running server; the state is remembered for the next start. |
| `9` | Listen failed: the server is running without a listening socket after a dead listener could not be rebound. Retry `Mobile.setDeviceState`, then stop and start if it keeps failing. |
| `10` | The start found another program on the port of `listenAddr`. Start again on another one, such as `127.0.0.1:0`, and use the new address. After a stop, ask for the address you had, so that your [file links](../operations/security-model.html#file-links) stay the same. |

New codes are only ever added: treat a code you don't know like `3`.

Codes `4` and `7` come only from a start that boots an account already on disk; `6` also covers the data dir. A start that comes up unauthorized (managed, or no account yet) reports the account's failures on `POST /v1/auth` ([Accounts](../auth/accounts.html)).

## Start it

```kotlin
import android.os.Handler
import android.os.Looper
import io.anyproto.any.mobile.Mobile
import java.util.concurrent.Executors

// One thread for every start and stop: a stop always ends before the next start.
val anyLifecycle = Executors.newSingleThreadExecutor()

class AnyService : Service() {
    override fun onCreate() {
        super.onCreate()
        anyLifecycle.execute { startServer() }
    }
    private fun startServer(): Boolean {
        // "127.0.0.1:0": the OS picks a free port; "" nodeconf and push pair = production; "" mode = standalone
        val res = Mobile.startWithResult(filesDir.absolutePath, "127.0.0.1:0", "", "", "", "", "")
        if (res.code != 0) {
            // one branch per code above, on the main thread
            Handler(Looper.getMainLooper()).post { showLaunchError(res.code, res.message) }
            return false
        }
        AnyClient.baseUrl = "http://${res.address}/v1"               // e.g. 127.0.0.1:41823
        AnyClient.listenerGeneration = res.listenerGeneration
        return true
    }
    fun onDeviceState(foreground: Boolean) {
        val state = if (foreground) Mobile.DeviceForeground else Mobile.DeviceBackground
        anyLifecycle.execute {
            var res = Mobile.setDeviceState(state)
            if (res.code == 9) res = Mobile.setDeviceState(state)    // retry listen failure once
            if (res.code == 9) {
                Mobile.stop()
                if (startServer()) AnyClient.reopenStreams()
                return@execute
            }
            if (res.code != 0) return@execute                        // code 8: not running
            val nextUrl = "http://${res.address}/v1"
            if (nextUrl != AnyClient.baseUrl || res.listenerGeneration != AnyClient.listenerGeneration) {
                AnyClient.baseUrl = nextUrl
                AnyClient.listenerGeneration = res.listenerGeneration
                AnyClient.reopenStreams()
            }
        }
    }
    override fun onDestroy() { anyLifecycle.execute { Mobile.stop() }; super.onDestroy() }
}
```

Use `filesDir` (or another app-private directory) as the data dir: it holds the wallet, the databases, files, and the search index for the account ([Data dir](../operations/data-dir.html)).

## Create or restore the account

An embedded server starts *unauthorized* on a fresh data dir — there is no `any init` on a phone. Onboard over HTTP:

```kotlin
// create a new account; the mnemonic comes back ONCE — show it and make the user save it
POST http://$addr/v1/auth      {}
// → { "accountId": "A8g1…", "created": true, "mnemonic": "w1 … w12" }

// or log in to an existing account with its phrase (same account id, fresh device key)
POST http://$addr/v1/auth      { "mnemonic": "w1 … w12" }
// → { "accountId": "A8g1…", "created": true, "login": { "accountId": "A8g1…", "sync": "unknown", … } }
```

A created account is open when the call returns, with no network. A login on a device that holds nothing of the account is not: the reply carries `login`, and every other route but the [revert of a pending deletion](../auth/accounts.html#deleting-the-account-from-the-network) and `POST /v1/account/access-code` answers `503 auth.login_pending` until the account has synced once from the network or from another device of the account. Show a "waiting for sync" screen and [follow `GET /v1/auth?wait=<revision>`](../auth/accounts.html#create-or-log-in) until `authorized` is true, on a client whose read timeout is above 25 s (`OkHttpClient.Builder().readTimeout(30, TimeUnit.SECONDS)`; the default is 10 s); the wait survives an app restart, and an account that has synced opens at once on later launches, offline too.

Until an account is booted every route except `/v1/health`, `/v1/shutdown`, `/v1/openapi.json`, `/v1/auth`, `/v1/auth/derive`, `/v1/auth/pair*`, `/v1/tokens`, `/v1/local-discovery` answers `401 auth.required`. On later launches a standalone server finds the wallet in `filesDir` and boots the engine on `startWithResult`; a managed one waits for `POST /v1/auth` again ([Accounts](../auth/accounts.html)).

## Then it is just HTTP

```kotlin
val client = OkHttpClient()
// "page": the built-in document type
val body = """{"type":"page","initialProperties":{"any":{"name":"From Android"}}}"""
val req = Request.Builder()
    .url("${AnyClient.baseUrl}/spaces/$space/objects")
    .post(body.toRequestBody("application/json".toMediaType()))
    .build()
client.newCall(req).execute().use { println(it.body!!.string()) }   // {"objectId":"bafy…"}
```

Live reads are the same streaming POST as everywhere else — read the response body line by line and split on blank lines ([JavaScript](javascript.html) shows the parser; the frame set is in [Subscriptions](../realtime/subscribe.html)).

## Lifecycle notes

- **One server per process.** A second start while running answers code `1`. Run every start and stop on one thread, as the sample does, so a restart waits for the stop before it.
- **Foreground and background.** Send both states with `Mobile.setDeviceState` off the main thread (as with `Mobile.stop()`; in rare cases the check can take about a second): `Mobile.DeviceBackground` when leaving the screen and `Mobile.DeviceForeground` on return. A call when not running answers code `8` and is remembered for the next start. On return, wait for `setDeviceState` to answer before sending the first HTTP request: hung background dials are flushed first, and an earlier request can reach another program that has taken the port, and gives it your token. Reopen open SSE streams when `listenerGeneration` or `address` changed; when unchanged (the usual case on Android), keep existing streams open. On code `9`, retry `setDeviceState`, then stop and start if it still fails. Work that must finish after leaving the screen, such as an upload, needs a foreground service or a scheduled job because Android blocks app network traffic shortly after backgrounding.
- **Background limits.** Use `stopNow()` from a deadline-bounded callback; `stop()` drains open streams with a 10 s ceiling. Neither waits on an in-progress `setDeviceState`.
- **Memory.** `stop()` returns the server's heap to the OS before it returns, unless a request outlives its 10 s drain; then, and after `stopNow()`, that happens only when the teardown ends. From `onTrimMemory`, call `trim()` on a worker thread while the server runs.
- **Push.** Pass the push node to `startWithResult` and cache each space's `SpaceInfo.push` keys in the Keystore so a notification extension can decrypt while the server is not running ([Push](../notifications/push.html)).

> **Why it matters.** The phone holds the whole database. There is no "mobile API" that returns less than the desktop one, no offline cache to invalidate, and no request that fails because the network is down — the app talks to `127.0.0.1` and sync happens whenever it can.
