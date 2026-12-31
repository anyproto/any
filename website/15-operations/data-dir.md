---
title: Data directory
description: The per-account layout under the data root, who owns each subdirectory, and what is safe to delete, copy or back up.
order: 30
---
# Data directory

`dataDir` (default `~/.any`) is a **root** that can hold several accounts. Each account keeps its wallet, network pin, instance lock, CRDT storage, file bytes and search index in its own subdirectory; the config file and the embedder model cache sit at the root and are shared.

## Layout

```
<root>/                          # dataDir, default ~/.any (mode 0700)
├── config.yaml                  # optional, if not passed via --config
├── models/                      # shared embedder model cache (all accounts)
├── server-<ip>-<port>.token     # standalone: a running server's own token (mode 0600)
├── wallet.key                   # LEGACY flat layout = the DEFAULT account;
├── network.json  server.*       #   its data stays directly at the root
├── sdk/  index/  files/         #   exactly as below
└── <accountId>/                 # every other account
    ├── wallet.key               # standalone: mnemonic (or paired 32-byte seed) + device key (mode 0600)
    ├── device.key               # managed: cached device key (mode 0600); the account key is never written
    ├── network.json             # the any-sync network this account's data belongs to
    ├── login.json               # only for an account logged in on this device: pending until its first sync, then complete
    ├── server.lock              # per-account single-instance lock (OS file lock)
    ├── server.pid               # holder's pid, for error messages only
    ├── server.addr              # holder's bound address, for the CLI only
    ├── sdk/                     # any-store databases — owned by the SDK; sdk.db also holds the local store, local-scope values and the files bookkeeping
    ├── files/                   # file content, one CARv2 per rootCid — owned by the SDK
    └── index/                   # local search and link index (index.db) — owned by the indexer
```

A `wallet.key` directly at the root is the legacy flat layout: it acts as the default account with its data flat at the root, and nothing migrates it. New accounts always nest. A standalone server keeps either the mnemonic or a paired 32-byte account seed together with the device key in `wallet.key` (plain JSON unless a passkey encrypts it; logging in later with the matching mnemonic upgrades a seed-only wallet in place while keeping the same device key); a managed server never writes the account key and caches only the device key in `device.key`, minted once so every login keeps the same peer id.

## What each part is

| Path | Owner | Contents | Derived? |
|---|---|---|---|
| `wallet.key` | server | standalone: the account credential (mnemonic or paired 32-byte seed) and this device's key | **no — the only copy of the device key** |
| `device.key` | server | managed: this device's key, reused on every login of the account | no — removing it registers this install as a new device |
| `network.json` | server | the id of the any-sync network the account's data belongs to, pinned on the first boot | no — without it the next boot adopts whatever network it starts on |
| `login.json` | server | whether a login on this device has seen the account's first sync: `pending` keeps the server closed, `complete` or no file opens it at once ([Accounts](../auth/accounts.html)) | no — removing a `pending` one opens an account that may have synced nothing |
| `server.lock` | server | the single-instance lock itself — an OS file lock, empty, released by the kernel when the process exits | yes |
| `server.pid` | server | the lock holder's pid, written after acquiring; names it in `409 auth.account_in_use` and nothing more | yes |
| `server.addr` | server | the lock holder's bound address; the CLI reads it when `--addr` is not given | yes |
| `server-<ip>-<port>.token` | server | standalone: the token the CLI calls this server with ([Security model](security-model.html#the-socket-loopback-and-tokens)); new on every start, removed on a clean shutdown | yes |
| `sdk/` | SDK | the CRDT storage — every space's change DAGs, materialized records, the tech space — plus the device-local store's `l_*` collections | CRDT content re-syncs from peers; local collections need a manual export for backup |
| `files/` | SDK | file bytes; a durable file's bytes are a cache, a non-durable file's bytes are the only copy | partly — see [Status and durability](../files/status-and-durability.html) |
| `index/` | indexer | `index.db` — BM25 + vector index and link edges per space, cursors, schema version; `index.db.lock` is present only while writes await a checkpoint and disappears after the idle flush or a clean stop | yes — rebuilt from the synced data |
| `models/` | indexer | the embedding model GGUF (~310 MB), one per root, not per account; `<model>.gguf.lock` beside it is the download lock (an OS file lock, held only while a server downloads, so servers under one root never fetch the model twice) | yes — re-downloaded |

> **Why it matters.** This directory *is* your database. There is no server-side copy to restore from — a device that syncs a space holds the whole space, and unsynced changes, the local store and non-durable file bytes exist nowhere else. It is not encrypted at rest: records, the local store and the search index are readable by anyone who can read the directory, and a plain `wallet.key` holds the mnemonic itself. Treat it the way you would treat a private key directory.

## What is safe to delete

| Delete | Effect |
|---|---|
| `index/` | safe; on the next start every space re-indexes from the beginning — full text first, then the embed drain, which can take a while on a large account. The boot does this itself for an `index.db` it cannot open (schema-version or chunk-target mismatch, a configured `index.vector.dim` that contradicts it, another embedder than the one that built it, an older on-disk format, or damage met while opening it: a broken header, an integrity-check failure after a crash, or a page that fails its checksum). |
| `models/` | safe when no server under this root is running; the model downloads again on next boot (a model already in a legacy `<account-dir>/index/models/` keeps being used from there) |
| `server.lock` | safe when no server is running; the lock lives in the kernel, not in the file, so a leftover file blocks nothing |
| `server.pid`, `server.addr` | safe any time; they only label the current holder |
| `files/` | **loses non-durable files** — bytes not yet backed up to the network have no other copy (a LAN peer that fetched them is luck, not custody). Use the cache endpoints or per-file offload instead ([Cache](../files/cache.html)). |
| `sdk/` | loses every unsynced change, forces a full re-sync of shared spaces and **loses the local store** (`/v1/local` collections have no automatic backup; a manual export can restore exported records), the local-scope values and the files bookkeeping (durable files download again, files not yet durable are gone); a wiped storage also restarts the index generation, which the indexer detects and re-indexes |
| `wallet.key` | **loses this device's key**. The account survives if you kept the mnemonic — `any init --mnemonic` derives the same account id with a fresh device key. |
| `network.json` | only to repair the pin: when the account was first booted on the wrong network, or the pin is unreadable (`500 auth.network_pin_corrupt`). Start the server on the account's network afterwards; that boot pins it again. |

## Backup and second devices

Back up the **mnemonic**, not `wallet.key`. Copying `wallet.key` to another machine duplicates the device key, which collides peer ids and breaks realtime sync between the two. Add a second device either with [device pairing](../auth/pairing.html) (`any auth pair` + `any devices pair`, which transfers only the 32-byte seed) or with the phrase:

```bash
any init --mnemonic-stdin < phrase.txt     # same account id, fresh device key
any run
```

The new device then cold-restores its spaces from the network (or from a nearby device over the [local network](networks.html)). Details in [Accounts](../auth/accounts.html) and [Devices](../auth/devices.html).

The local store never syncs; it moves by hand. `any local export --out local.anyenc.gz` on the source server and `any local import local.anyenc.gz` on the authorized destination copy it. With no scope or names the export takes every local collection; `--scope account` or `--space ID` plus `--names a,b` narrows it. The file holds the selected collections and their indexes — no CRDT data, no `files/` bytes. Import overlays matching ids and commits in chunks, so a failure can leave earlier chunks committed. Examples: [Local store](../reference/cli.html#local-store); contract: [HTTP API](../reference/http-api.html#export-and-import-local-collections).

## Account selection

Which account a standalone `any run` boots is decided in this order: `auth.walletPath` / `--wallet`, then `account:` / `ANY_ACCOUNT` / `--account`, then the root `wallet.key`, then a sole `<root>/<id>/`. With several accounts and no selector the server starts unauthorized and `POST /v1/auth` picks one. `GET /v1/auth` lists the accounts a root holds. A managed server resolves nothing from disk: its host names the account over `POST /v1/auth` on every launch.

```bash
any auth status
```

Two servers may share a root as long as they serve different accounts on different ports; the lock is per account.

## Network pin

An account's data only makes sense on the any-sync network that wrote it. The first boot records that network's id in the account dir's `network.json`, and a server configured for another network refuses the account before touching its dir: `any run` exits naming both ids, `POST /v1/auth` answers `409 auth.network_mismatch` with `details.pinned` and `details.configured`. Keep one data root per network ([Networks](networks.html)).

## Storage upgrades are one-way

On boot, an `sdk.db` in an on-disk format older than the one the server's storage engine writes is replaced by a copy in that format before anything reads it. The copy needs room for a second `sdk.db`, and nothing else may open `sdk.db` during that boot: a tool that has it open stays on the replaced file. When the copy cannot be made or put in place (no room, a local-store index that does not build again) the old file stays and the next boot tries again. An `index.db` in a format older than the indexer reads is removed and rebuilt. A build pinned to an older storage engine refuses a database in the newer format, older ones as damaged; the file is intact, the old code just does not recognize the format. Keep a copy of the data dir if you need the option to downgrade.

## Mobile

Embedded servers (the Android `.aar`, the iOS `.xcframework`) use the same layout under a directory the host app provides; the embedder model and the vector leg are never present there ([Builds and CI](builds-and-ci.html)).
