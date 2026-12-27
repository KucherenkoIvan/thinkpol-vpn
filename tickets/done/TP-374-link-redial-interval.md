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
- Joining by a link: it doesn't wait. It has one endpoint and a person waiting, and an approval near the link's end would be missed for good.
- A previous credential that is tried only once the other endpoints failed, at an endpoint that already had its dial: it waits for that endpoint's next one.
- A lossy link on a later endpoint with an interval near an hour: each replacement of it counts as a dial, so the way back to an earlier endpoint opens only once the replacements stop.

## Done when
With the interval set, a link that comes up and dies again and again, and a machine that never answers, are each dialed no more often than it says, while the other transport to the same machine takes over at once. Without it nothing changes.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress — owner: agent-path, branch: tp-374-link-redial-interval
- 2026-12-27 review answered (two reviewers). Fixed: the way back to an earlier endpoint could close a working link whose endpoint had no dial left, so it now waits for the endpoint in use too; joining is left out of the interval. Not worth it: the previous credential's wait.
- 2026-12-27 in-progress → review — `make lint` and `make test` pass; no lab run by the author
- 2026-12-27 review → done, merged: lint, unit tests and the full lab pass
