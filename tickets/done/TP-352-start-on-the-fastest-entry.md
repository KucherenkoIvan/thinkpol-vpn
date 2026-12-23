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
- In the map: `[device-a, {fastest: [server-1, server-2]}, server-3]`, right after a device, on a path to a server. Both ends' sections say so, and the relay right behind the entries learns only that it follows.
- Measuring starts with the first traffic after a link to an entry came up; there is no other signal for "connected" or "the network changed", since a network change breaks every link. Five probes, about 0.4 s apart, go through each entry, and the shortest trip counts. The fastest must beat the first one by 20 ms and by a fifth.
- Only the first hop. Relays further on keep the list's order.

## Won't handle
- An entry that turns slow while it still works: the device stays on it until it reconnects.
- An entry with a short delay but little bandwidth: only the delay is measured.
- `spread`: below the encryption connections can't be told apart, so it would send one download's packets through two entries with different delays, which slows it down. An admin can give each device the list in another order.
- An entry that answers the test itself to look fast: it attracts the device, and still can't read anything.
- An entry whose links stay up but whose way on was broken while the device measured: it isn't measured again until some entry's link comes up anew.
- With a relay behind the entries: if the first two probes after the move are both lost, the relay hears of the move late, and the device goes back to the first entry for 20 to 40 s. Once in some 1000 simulated starts with 2% loss on every link.
- A link that loss breaks and that comes back is measured again: ten small packets, and at most one move. Under a full download the entry in use can look slower than it is, so that move can be to the slower one.
- Two chains of one device in use at once, sharing a relay behind the entries, whose measurements end on different sides of the 20 ms: the relay sends everything back one way, so they can move after each other every 20 to 40 s. The same if only one of them asks for the fastest, or only some of the paths to one server do.
- The exit learns the id of the entry a probe went through, not its address, also with a relay in between.

## Done when
In the lab, a device whose first entry has the slow way onward is on the other one within a few seconds of connecting, an open download survives when that one dies, and two equal entries with jitter don't make it move.

## Notes
- The simulated chain tests of TP-031 say 15 ms a link but run with none: the memory transport ignores `Latency` on datagram links. Fix that here, and the times in that ticket's table.

## Log
- 2026-12-23 created in backlog, from a spike
- 2026-12-23 backlog → in-progress — owner: agent-tp-352, branch: tp-352-fastest-entry
- 2026-12-23 built and reviewed. The review found two starts that stayed on the slow entry: a restarted device behind a relay that still followed its last session, and a network whose slower entry came up first. Both are fixed. A change of network was tested only in the simulation, not in the lab or on a real device.
- 2026-12-23 in-progress → review
- 2026-12-23 review → done — merged
