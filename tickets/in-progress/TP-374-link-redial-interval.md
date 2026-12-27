---
id: TP-374
title: "A setting caps how often a dead link is redialed"
milestone: M4
area: dataplane/path
stream: core
repo: thinkpol-vpn
size: S
depends_on: []
refs: [docs/design/link-health.md#the-endpoint-rule-and-cooldowns, docs/design/configuration.md#configjson]
owner: agent-path
branch: tp-374-link-redial-interval
---

## Goal
A link that dies is redialed within seconds, for as long as it takes. On a device whose processor sleeps, links die about once a minute, and a machine it can't reach is dialed all night. Phones, computers and servers need different numbers, so the interval becomes a setting.

## Decisions
- `link_redial_interval_ms` in `config.json`, on devices and servers alike (name and purpose: owner, 2026-12-27). Whole milliseconds, 0 to 3600000. The default, 0, is today's behaviour.
- An endpoint is dialed at most once in that time, counted from the start of its last dial and spread as other waits are. It doesn't matter whether that dial failed or its link came up and died later. So a link that lived longer than the interval is redialed at once.
- Each endpoint has its own count: after `reality` died, `udp` to the same machine is dialed without waiting.
- A new map starts the count again, as it does today's waits. Replacing a degraded link keeps its own limits (`transports.reality.redial`).
- It takes effect at the next start, as the other settings do.

## Won't handle
- Redialing when a screen turns on or a network changes, and waits that grow for a machine that stays silent: the phone app's own work.
- An interval per machine, per transport or in the map.

## Done when
With the interval set, a link that comes up and dies again and again, and a machine that never answers, are each dialed no more often than it says, while the other transport to the same machine takes over at once. Without it nothing changes.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress — owner: agent-path, branch: tp-374-link-redial-interval
