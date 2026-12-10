---
title: Networks
description: Pick the any-sync network before your first `any init` — production default, staging or local nodeconf via ANY_NETWORK_NODECONF_PATH, or the offline placeholder.
order: 15
---
# Networks

Any syncs each account against one **network** configured by a *nodeconf* YAML. With nothing configured, the binary joins **production**. Choose your network before running `any init`, and give each network its own data root.

| You want | Setting |
|----------|---------|
| **Production** | Default — configure nothing. |
| **Staging or self-hosted nodes** | Set `ANY_NETWORK_NODECONF_PATH=/path/to/nodeconf.yaml` (or `network.nodeconfPath` in config). |
| **Isolated local sandbox** | Point `ANY_NETWORK_NODECONF_PATH` at the repo's placeholder file (below). |

## Run in an isolated sandbox

The repository includes `internal/config/nodeconf-placeholder.yml`, a valid `networkId` with unreachable node addresses. The server runs every endpoint locally without syncing or touching production:

```sh
export ANY_NETWORK_NODECONF_PATH="$PWD/internal/config/nodeconf-placeholder.yml"
export ANY_DATA_DIR="$HOME/.any-sandbox"
export ANY_INDEX_EMBEDDER=none      # skip downloading the embedding model
any init
any run
```

Two devices on the same LAN still discover each other over mDNS even with the placeholder; set `p2p.enabled: false` in config for complete isolation.

> **Note.** Production push notifications are enabled only when using the embedded production network. Custom or placeholder networks leave push off unless `push.peerId` and `push.addrs` are configured ([Push](../realtime/push.html)).

For nodeconf fields, node roles, self-hosting, and global P2P configuration, see [Networks (operations)](../operations/networks.html).
