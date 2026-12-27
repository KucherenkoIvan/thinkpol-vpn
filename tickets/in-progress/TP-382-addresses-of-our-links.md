---
id: TP-382
title: "One place works out the addresses of our links"
milestone: M5
area: agent, dataplane
stream: core
repo: thinkpol-vpn
size: S
depends_on: [TP-378, TP-379]
refs: [S4, docs/design/server-agent.md#server-agent-one-worker-per-space]
owner: agent-link-addresses
branch: tp-382-one-place-for-our-links-addresses
---

## Goal
The kill switch, a server's workers and the route table each work out which addresses the node's own links go to: `entries`, `dials` and `endpointsOf`. They skip programs, ports and invalid addresses differently. One function answers for all three, so they can't come to disagree: a difference is either an address let out that shouldn't be, or a link that can't connect.

## Decisions
- The owner, 2026-12-27: one of its own, right after the two tickets that add to it.
- It gives address, port, protocol, the way out (the uplink or the exit interface) and whether the address was learned; each user takes what it needs.
- The strictest of the three decides what is left out.

## Done when
There is one function, the three are gone, and a table test covers it with a program's endpoint, no port, an exit interface and a learned address. The kill switch, relay and direct way labs pass.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress — owner: agent-link-addresses, branch: tp-382-one-place-for-our-links-addresses
