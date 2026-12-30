# 30 — Global p2p

Direct device-to-device sync across the internet, next to the
local-network layer. Two devices that share a space, or two devices of
one account, connect to each other over iroh — QUIC carried by a relay
until the two sides hole-punch a direct path — and sync without a sync
node in the middle.

The SDK owns the layer (`docs/global-p2p.md` and
`docs/account-discovery.md` in `any-sync-sdk`); this file is what `any`
adds: the packaged relays, the configuration block, and the surfaces
that show it working.

## What `any` decides

- **The relays are packaged.** An unconfigured binary joins the
  production network, so it gets the production relays and the pkarr
  relays with it (`internal/config/p2p_global_prod.go`), and the layer
  runs with no config file. A config that names a nodeconf gets relays
  only by naming them — the same pairing push and access use, and what
  keeps staging, local infra, self-hosted networks and every test off
  Anytype's relays.
- **Each relay list defaults independently.** Naming your own relays
  keeps the packaged pkarr relays and the other way round, so no
  half-configured block can leave the transport empty and silently
  resolve the whole layer off.
- **Enablement is derived, not defaulted.** `p2p.global.enabled` absent
  means "on exactly when relay URLs are known". An explicit `false`
  always wins for permanent global P2P (no standing iroh endpoint or
  relay session; see § Relay-only device pairing below for ephemeral
  pairing tunnels); `ANY_P2P_GLOBAL_ENABLED` is the same switch without
  a file.
- **An explicit `p2p.enabled: false` turns both layers off.** The two
  are independent and `p2p.enabled: false` with
  `p2p.global.enabled: true` remains a valid setup — but a config whose
  whole content is "turn peer-to-peer off" must not acquire an iroh
  endpoint from a packaged default nested under the key it set false.
- **A block the layer cannot run with fails at config load**
  (`validateGlobalP2P`), naming the key the operator wrote, rather than
  aborting the boot from inside the SDK.

## Relays

A relay forwards an end-to-end-encrypted QUIC stream between two
devices that cannot reach each other directly, and runs the address
discovery that lets them find a direct path. It has no identity key and
no peer id — clients name it by URL and authenticate it by its ordinary
web certificate — it stores nothing, and relays never talk to each
other, so two devices must share one for a relayed path. A device
probes the configured relays and keeps a session to the nearest.

The pkarr relay is different in kind: it holds one small signed,
encrypted record per account, keyed by a key derived from the account
identity. That record is how this account's own devices find each
other, and how a device holding nothing but the mnemonic finds them.
The packaged default is two Anytype hosts, equal peers with no
replication between them: a device publishes to every configured pkarr
relay and reads the newest packet any of them holds, so either one
alone keeps discovery and cold recovery working. A host sees an opaque
key, an opaque blob and the address that published it.
Without a pkarr relay the account layer stays off and devices know each
other only through the records of the spaces they share.

## Advertising is a one-way door

The first boot with the layer on writes this device's ticket row into the
records of every space it holds, and records are never deleted — the store
has no delete. Turning the layer off afterwards stops the heartbeat and
stops new rows; it does not remove the ones already written, and they stay
replicated to every member of those spaces until they age past the disable
threshold and are ignored.

A row names a device's endpoint id and its home relay, nothing else — no
address, and it is encrypted with the space read key, so only members read
it. But shipping the layer on by default means every production device
writes one, and no config change takes it back. `any` exposes no per-space
advertising switch; the SDK's `Space.SetP2PAdvertise` gates only future rows.

## The ticket never carries an IP

The endpoint ticket a device publishes into a space's records is
relay-only by construction: it names the device's endpoint id and its
home relay, never its addresses. Direct paths come from relay-mediated
hole punching afterwards, so joining a space never reveals where its
members are. This is why the SDK refuses to start the layer with no
relay configured — the ticket would otherwise have to carry addresses.

## Surfaces

`GET /v1/debug/p2p` returns both layers in one snapshot. The top-level
fields are the LAN layer; `global` carries this device's endpoint id,
its ticket and home relay, whether the relay session is up, every peer
known through records, and the account record's own state (`account`:
relays, sibling device count, whether this device's entry is in it,
last resolve and publish, last error).

Each peer in `global.peers` carries the sources that know it (`lan`,
`global`, `account`), its `lastSeen` and the `tier` derived from it —
`active`, `stale` or `dormant` — which is what sets how often it is
dialed. A peer in the `disabled` tier is not listed at all, so a device
silent for 30 days reads the same as one that was never advertised. A
peer can carry `lan` here too: a device on the same LAN that a space's
records also name appears in both lists.

`GET /v1/spaces/{spaceId}/sync-status` counts the paths one space is
syncing over right now: `networkPeers` (sync nodes), `localPeers` (LAN)
and `globalPeers` (internet-wide direct), with `p2p` summarizing the
two direct counts as one state.

A space syncing with `networkPeers: 0` and `globalPeers: 1` is the
layer doing its job: no node in the path.

## Reading the numbers

- `global.relayConnected: false` means this device can dial out but
  cannot be reached. A ticket is empty until the session is up.
- `account.enabled: false` means no pkarr relay is configured. Own
  devices are then found only through shared spaces, and a device
  holding only the mnemonic cannot find them at all.
- A device silent for 30 days is in the `disabled` tier and is left
  out of `global.peers` entirely. Its record stays (records are never
  deleted) and is ignored until its timestamp moves.
- `account.clockAheadMs` non-zero means a sibling device's clock runs
  ahead of this one's; the record is signed past it so a slow clock is
  not locked out.

## Cost

The relay session costs about 315 B/min per device whether or not
anything is connected — four relay pings a minute, not tunable. An idle
global connection adds ~170 B/min at the default 60 s keep-alive. A
dial that finds nobody home costs about 13 KB of retransmitted
handshake; the rate limit (6/min, one in flight) and the per-tier
backoff bound that.

A device keeps only as many global connections as cover its spaces. A
read of a file that is not durable and that no connected peer holds
dials more peers of that space, the file author's devices first, at
most three per read and inside the dial rate limit; those connections
close after five idle minutes.

While a sync node stream is up, global peers receive nothing: head
updates go through the nodes. A device with no node stream asks its
connected global peers for pushes and becomes their sole path.

## Relay-only device pairing

Device pairing (`33-pairing.md`) reuses `p2p.global.relayUrls` on ephemeral,
relay-only iroh endpoints (no local addresses advertised, no hole punching,
no space-record ticket). This is the single enablement rule
(`config.P2P.PairingEnabled()`, surfaced in `GET /v1/auth` →
`capabilities.pair`):

- Pairing is enabled iff `config.P2P.PairingRelayURLs()` is non-empty —
  that is, `p2p.global.relayUrls` contains at least one clean HTTP(S)
  origin/path URL accepted by `pairing.NormalizeRelayURL` (ASCII host, no
  userinfo, query, fragment, IPv6 zone ID, or disallowed control/invisible
  characters, and at most 255 bytes) **and**
  either global P2P is enabled or the relays were configured explicitly and
  `p2p.enabled` is not `false`. Pairing skips configured relays that fail
  those checks (deduplicating normalized URLs) and logs one boot-time `WARN`
  (without URLs or secrets) whenever any configured relay is skipped or all
  are filtered out; both devices must share at
  least one usable pairing relay. Note: do not put secrets anywhere in
  `p2p.global.relayUrls` (userinfo, query, or path) — a device's advertised
  endpoint ticket carries its home relay URL verbatim (replicating to members
  of shared spaces and appearing in `GET /v1/debug/p2p`).
- On the embedded production network, packaged relays enable pairing by
  default unless `p2p.enabled: false` or `p2p.global.enabled: false`
  (with no explicit `relayUrls`) suppresses them. In particular, a
  production mobile build that disables global P2P (`GlobalP2P = -1`)
  without passing explicit `RelayUrls` cannot pair (`capabilities.pair:
  false`).
- On a custom or staging network, passing explicit `p2p.global.relayUrls`
  enables pairing even when `p2p.global.enabled: false` turns off permanent
  global P2P, unless `p2p.enabled: false` disables P2P altogether.
- Embedded mobile hosts supply comma-separated HTTPS relay URLs and the
  `GlobalP2P` tristate through `embedded.Options.RelayUrls`, Android
  `Mobile.startWithOptions(StartOptions)`, or iOS
  `AnyLibStartWithOptions(AnyLibStartOptions)`. Invalid `relayUrls` (not
  HTTPS or rejected by `pairing.NormalizeRelayURL`) or `globalP2P = 1`
  without relays fail up front with code `5` (`CodeBadOptions`).
