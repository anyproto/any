---
title: Configuration
description: Config file, environment variables and flags — their precedence, and a reference of every key.
order: 20
---
# Configuration

Configuration comes from three layers, each overriding the last: a YAML file, `ANY_*` environment variables, then command-line flags. A missing file is not an error — every key has a default, and a bare `any run` works (with several accounts in the root and no selector it starts unauthorized and waits for `POST /v1/auth`). This page is the `any` server's; the runtime has its own [anybao.toml](../reference/anybao-toml.html).

## Local embeddings

The one setting most installs change: `index.embedder: auto` runs locally alone unless `index.openai.apiKey` is set (then online primary + local fallback), while `local` always keeps every embedding on the device. Save this as `any-config.yml`:

```yaml
index:
  embedder: local
```

```bash
any run --config ./any-config.yml
```

The GGUF downloads on first boot if it is not in the root's model cache; full-text search works while it downloads and vector search reports `unavailable` until the model and the llama.cpp libraries are in place ([Embedders](../search/embedders.html) — model, platforms, other providers). The key governs search embeddings only: the sync network is [nodeconf](networks.html), and an agent's models are `anyrt`'s.

## Sources and precedence

1. **File** — `--config PATH`, else the first of `$XDG_CONFIG_HOME/any/config.yaml`, `~/.config/any/config.yaml`, `<data-dir>/config.yaml`.
2. **Environment** — prefix `ANY_`, underscores map to nested keys (`ANY_LISTEN_ADDR` → `listen.addr`).
3. **Flags** — override both.

```bash
ANY_LOG_LEVEL=debug any run --config ./any-config.yml --addr 127.0.0.1:7002
```

## Common flags and settings

Most deployments only override a handful of keys (see [Server configuration](../reference/config.html) for every key, default, env var, and precedence rule):

- **Process & flags:** `--config`, `--data-dir` (`~/.any`), `--mode` (`standalone` or `managed`), `--account` / `--wallet`, `--addr` (`127.0.0.1:2046`), `--passkey-stdin` (when decrypting a wallet under a supervisor), and `--log-level`. See [Server flags](../reference/config.html#server-flags).
- **Network & peer-to-peer:** `network.nodeconfPath` / `ANY_NETWORK_NODECONF_PATH` selects the any-sync network (omitting both joins the embedded production network); `p2p.enabled` (`true`) enables LAN mDNS + QUIC discovery alongside global iroh relays (`p2p.global.*`). See [Core keys](../reference/config.html#core-keys).
- **Search index (`index.*`):** `index.enabled`, `index.embedder` (`auto` | `local` | `ollama` | `openai` | `none`), `index.vector.mode` (`ivfsq`), and `index.search.adaptiveWeights`. See [Search index (`index.*`)](../reference/config.html#search-index-index).
- **Files & push:** `files.gcInterval` enables periodic cache sweeps (`""` disables background GC by default), `files.publicReadBaseUrl` overrides advertised file read nodes, and `push.peerId` / `push.addrs` configure mobile push ([Push notifications](../realtime/push.html)). See [Files and push](../reference/config.html#files-and-push).

The passkey is the one secret the server may need at boot. It arrives from `ANY_WALLET_PASSKEY` (or `auth.passkeyEnv`) or `--passkey-stdin` — never an interactive prompt.

## A complete example

A staging nodeconf, local embeddings, periodic file-cache cleanup and a log file (paths are yours to replace):

```yaml
dataDir: ~/.any
listen:
  addr: 127.0.0.1:2046
network:
  nodeconfPath: /etc/any/nodeconf.yaml     # omit to join production
index:
  embedder: local
  search:
    adaptiveWeights: true
files:
  gcInterval: 1h
log:
  defaultLevel: info
  outputPaths: ["/var/log/any/server.log"]
```

> **Note.** With nothing configured the binary joins the **production** any-sync network from an embedded node configuration. Tests and staging setups must point `network.nodeconfPath` (or `ANY_NETWORK_NODECONF_PATH`) elsewhere — see [Networks](networks.html).

## First run

`any init` with no config and no data dir creates `~/.any/` (mode 0700), generates an account under `~/.any/<accountId>/wallet.key` (plain unless `ANY_WALLET_PASSKEY` is set) and prints the mnemonic to stderr once. `--mnemonic` / `--mnemonic-stdin` derive an existing account instead — same phrase, same account id, fresh device key. `any run` on a fresh root starts unauthorized and waits for `POST /v1/auth`, the HTTP flavour of init for UI onboarding; a managed server starts that way on every launch ([Accounts](../auth/accounts.html)).

The full key list with every environment variable is also in the [config reference](../reference/config.html).
