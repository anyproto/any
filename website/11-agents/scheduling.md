---
title: Scheduling & triggers
description: Synced CRDT trigger records for cron, one-shot, and chat event jobs, device ownership pins, active-instance election, and run monitoring.
order: 30
aliases:
  - "/scheduling/cron.html -> #cron-triggers"
  - "/scheduling/once.html -> #one-shot-triggers"
  - "/scheduling/event-triggers.html -> #event-triggers"
  - "/scheduling/device-pins.html -> #device-pins-and-election"
  - "/scheduling/runs-and-monitoring.html -> #runs-and-monitoring"
---
# Scheduling & triggers

Triggers are CRDT records in the `agent_triggers` dataset on the agent space's `bao/triggers/v1` child object. Every 5 seconds each running `anyrt` reconciles those records: claiming unassigned work, running owned jobs, and publishing synced `agent_runs` summaries. Records sync across devices; execution runs only on the owning running device. See [Trigger schema](../reference/trigger-schema.html) for every field.

## Creating and addressing triggers

Resolve the hidden `agent_trigger` harness type, derive the `bao/triggers/v1` anchor child, and find its `<typeId>_agent_triggers` storage collection (guest code simply passes `"agent_triggers"` to `c.upsert_record`):

```sh
TRG=$(curl -s "http://127.0.0.1:2046/v1/spaces/$SPACE/types?includeHidden=true" \
  | jq -er '.types[] | select(.xKey=="agent_trigger") | .id')
ANCHOR=$(curl -s -X POST "http://127.0.0.1:2046/v1/spaces/$SPACE/bundles/bao%2Fv1/children" \
  -H 'Content-Type: application/json' \
  -d "{\"seed\":\"bao/triggers/v1\",\"type\":\"$TRG\"}" | jq -er .objectId)
TRIGGERS=$(curl -s "http://127.0.0.1:2046/v1/spaces/$SPACE/datasets" \
  | jq -r '.datasets[].name | select(endswith("_agent_triggers"))')
```

Test a trigger program one-shot first with `anyrt run <name@vN> --from-space bao --args '{…}'`. Deleting a trigger record tombstones its id server-side; use a fresh slug to recreate one.

## Semantics at a glance

| | `cron` | `once` | `event` |
|---|---|---|---|
| Fires when | `now ≥ next occurrence`, armed strictly forward | `now ≥ spec.at` and `lastRunAt` unset | new message lands in watched `chat_messages` |
| Missed while down | skipped — no wake-and-replay burst | fires late on next tick | skipped — live arrivals only |
| After firing | re-arms strictly forward | sets `enabled: false`, keeps record as audit trail | keeps watching |
| Failure | increments `consecutiveFailures` toward breaker | consumes shot (no retry) | increments `consecutiveFailures` toward breaker |

## Cron triggers

`spec` takes either `{"cron": "0 8 * * *"}` (5-field UTC expression; 6/7-field also accepted) or `{"every_s": 900}` (counts from previous fire — use `cron` when wall-clock alignment matters):

```python
c = use("agent:any@v1")
anchor = c.bundle_child(space, "bao/v1", "bao/triggers/v1")["objectId"]
c.upsert_record(space, anchor, "agent_triggers", "inbox-watch", {
    "name": "inbox watch", "kind": "cron", "spec": {"every_s": 900},
    "program": "mailWatch@v1", "args": {"space": space, "chatId": chat_id},
    "enabled": True, "maxConsecutiveFailures": 3,
})
```

Editing `spec`, `program`, `args`, `name`, `limits`, or `maxConsecutiveFailures` rebuilds and re-arms forward; flipping `enabled` from `false` to `true` resets the circuit breaker and re-arms forward.

The runtime also manages **code-owned standing crons** (`rollup`, `extraction`, `linkgen` enabled by default; `evolution`, `decay`, `reflection` disabled by default) tied to the active-instance election — edits to those rows are overwritten at boot.

## One-shot triggers

`spec` is `{"at": <unix seconds>}` (numeric epoch, not `{"$date": …}`). Ideal for reminders (`agent:remind@v1`) and deferred backfills:

```python
c = use("agent:any@v1")
anchor = c.bundle_child(space, "bao/v1", "bao/triggers/v1")["objectId"]
c.upsert_record(space, anchor, "agent_triggers", "remind-standup", {
    "name": "standup", "kind": "once", "spec": {"at": now() + 20 * 60},
    "program": "agent:remind@v1", "args": {"space": space, "chatId": chat_id, "text": "stand up"},
    "enabled": True,
})
```

A `once` fires at most once: it disables itself (`enabled: false`) and stamps `lastRunAt` and `lastStatus` (`ok` / `error` / `interrupted`) before running. To re-arm, clear `lastRunAt` (`null`) and set `enabled: true` alongside a fresh `at`.

## Event triggers

`spec` watches a single chat: `{"dataset": "chat_messages", "objectId": "<chatId>", "spaceId": "<spaceId?>"}` (omit `spaceId` for the agent space; arbitrary datasets and `filter` are not supported). One live SSE watch runs per distinct `(spaceId, objectId)`:

- Fires on **newly added messages only** (not edits or reactions, never messages sent under this agent's own `agent.name` or anonymous agent messages, and never backlog from when the device was offline).
- Passes `args` plus `args["event"] = {"space", "objectId", "messageId", "text", "agent"?, "attachments"?}`.
- Remember to guard on `ev.get("agent")` when posting under a distinct agent name so acks do not loop.

**The chat responder (`chat-watch`):** Boot seeds a reserved trigger (`program: "internal:chat-watch"`) that routes general-chat messages into the Bao conversation loop (including reconnect snapshot backlog, mid-run injection, and waiting for overlays). Pausing (`enabled: false`) or repinning its `owner` controls where Bao answers. If deleted, reseeding uses generation ids (`chat-watch-g2`, …).

## Device pins and election

| `owner` value | Meaning |
|---|---|
| `<peerId>` | Pinned to that device (`GET /v1/devices`); fires offline or in standby whenever that runtime runs |
| `""` or `anyrt-<pid>` | Unassigned; claimed and stamped by whichever device currently wins the `bao` active-instance election |

Each runtime registers `apps.bao` on `PUT /v1/devices/me` and polls `GET /v1/devices` every 10 s (`active.bao`). Move the active role manually with `POST /v1/devices/activate {"app":"bao","peerId":"<target>"}`. Standby devices pause `chat-watch` and standing jobs, **but continue firing triggers pinned to their own `peerId`**. Up to one 10 s poll window of overlap is possible on handoff, so make periodic programs idempotent.

> **Why it matters.** Pins let an always-on server or home box own scheduled jobs while your laptop handles interactive chat — using the same encrypted dataset without a central scheduler.

## Runs and monitoring

Every run appends a synced summary to `agent_runs` on `bao/runs/v1` (keyed by `runId`, ordered by `startedAt`, carrying `triggerId`, `device`, `status`, `errorType`, `tokens`, `costUsd`, `model`) and stamps scheduler state (`lastRunAt`, `lastStatus`, `consecutiveFailures`) back on the trigger row.

- **Circuit breaker:** After `maxConsecutiveFailures` (default `3`), `enabled` flips to `false` and `lastStatus` becomes `auto_disabled`.
- **Health markers:** Inert definitions stamp `invalid_spec` or `unsupported_source` directly onto `lastStatus`.

### Loopback control API (`127.0.0.1:7010`)

`anyrt serve` exposes a local control API that inspects live state and writes trigger mutations back through to the dataset:

- `GET /triggers`, `GET /triggers/:id`, `GET /triggers/:id/runs`
- `PATCH /triggers/:id` (`{spec?, enabled?}`), `POST /triggers/:id/enable`, `POST /triggers/:id/disable`
- `POST /run` (`{program, args?}` or `{source, args?, program?}` — inline diagnostic or UI-helper run, not gated by election)
- `POST /break/:runId` (`{"hard": bool}` — soft break escalates to hard after 20 s)
- `GET /election`, `GET /status`
