---
id: TP-352
title: "A device starts on the fastest entry"
milestone: M3
area: dataplane/path
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-351]
refs: [R6, R7, docs/design/overlay.md#data-plane-every-node-one-binary]
owner: agent-tp-352
branch: tp-352-fastest-entry
---

## Goal
A chain with several entries uses the one with the shortest way to the exit, not the first in the list, when the admin asks for it in the map.

## Decisions
- `lowest-latency` of PRD R6, if it is cheap (owner, 2026-12-23). A spike showed it is: 160 ms became 60 ms about 2 s after connecting.
- **Measured when it matters, not all the time:** after connecting, and after the device's network changed. The round trip counts from the device to the exit and back, through each entry, with the test packet failover already has. No measuring while connected: that is most of the code, and it adds a rhythm a censor can see.
- The fastest goes first in the list, and failover works from there as today: it leaves a dead entry within seconds, and comes back to the fastest.
- On such a list the device always decides and the exit follows. A relay that several entries share follows the device too; without that the prototype moved back and forth.
- One setting, in the map, on the list of entries. Without it the list is used in order.
- Only the first hop. Relays further on keep the list's order.

## Won't handle
- An entry that turns slow while it still works: the device stays on it until it reconnects.
- An entry with a short delay but little bandwidth: only the delay is measured.
- `spread`: below the encryption connections can't be told apart, so it would send one download's packets through two entries with different delays, which slows it down. An admin can give each device the list in another order.
- An entry that answers the test itself to look fast: it attracts the device, and still can't read anything.

## Done when
In the lab, a device whose first entry has the slow way onward is on the other one within a few seconds of connecting, an open download survives when that one dies, and two equal entries with jitter don't make it move.

## Notes
- The simulated chain tests of TP-031 say 15 ms a link but run with none: the memory transport ignores `Latency` on datagram links. Fix that here, and the times in that ticket's table.

## Log
- 2026-12-23 created in backlog, from a spike
- 2026-12-23 backlog → in-progress — owner: agent-tp-352, branch: tp-352-fastest-entry
