---
id: TP-031
title: "Chains survive a dead entry or relay"
milestone: M3
area: dataplane/path
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-030, TP-322]
refs: [R6, R7, docs/design/overlay.md#data-plane-every-node-one-binary]
owner: agent-tp-031
branch: tp-031-chain-failover
---

## Goal
A chain's entry and its middle hops can be a list of nodes. When one dies, traffic moves to the next one and open connections survive.

## Decisions
- In the map builder's spec an entry or a middle hop of a path can be a list of nodes, used in the order written. The builder expands it into one plain path per combination, so links, roles, loops and the MTU are checked for every member, and the map's format doesn't change.
- A break past the first hop is found by the two ends, with probes through to each other. Only traffic starts one: a packet nothing answered for 2 to 3 s. Up to four probes follow about 1 s apart, and only when none is answered does the traffic move. Idle, or answered, a tunnel sends none.
- Relays send no such probes. A relay that sees by its own links that it has no way on says so to a probe; the relay before it then tries its next hop, or passes the word back. That is why two lists in a row need nothing more.
- A probe tells the relays it passes which way its sender uses now, and they send the traffic back the same way: a relay can't see that the device lost its link to an entry.
- Coming back: an earlier node takes over again once its link has been up for the hold-down (20 s, as before) and, if it had failed further on, once a probe through it was answered. That probe goes 20 to 40 s after the failure and then as often, only while there is traffic.
- The end that leads takes the follower's path once its own has been silent for 2 s: in a download only one end may see the break.
- The path layer's pluggable selectors went: nothing used them.

What happens in `ru1|ru2 -> mid1|mid2 -> nl`, with traffic on `ru1 -> mid1`. Times until packets are answered again, on the fake clock with 15 ms and 0.5% loss per link, upload and download, the device leading and following (`TestAChainSurvivesABreakAnywhere`, 100 runs each; corrected by TP-352: the first table was measured without the delay):

| Break | What happens | Time |
|---|---|---|
| `ru1` dead | the device sees its own link die and goes to `ru2`; the relays follow its probe | 2.4–3.4 s |
| `mid1` dead | `ru1` sees its own link die and goes to `mid2`; the device stays on `ru1` | 2.4–3.4 s |
| `mid1` up, its link to `nl` dead | `mid1` answers the probe with no way on, `ru1` goes to `mid2`; the device stays on `ru1` | 2.4–4.4 s |
| `ru1` up, its links to both mids dead | `ru1` answers the probe with no way on, the device goes to `ru2` | 2.4–5.0 s |
| the same, and `ru1` doesn't even say so | four probes go unanswered, then the device goes to `ru2` | 2.4–8.4 s |
| `mid1` cut from `nl` and `ru1` from both mids | `ru2` too finds `mid1` without a way on and goes to `mid2` | 2.4–6.4 s |
| `nl` dead | traffic stops; `status` says no path in use, with an empty `via`, then health `exit_no_handshake`; a device with traffic sends a probe or two every few seconds | until `nl` is back, then 0.2 s |

Random series of cuts that always left some way through (`TestAChainFindsTheWayThatIsLeft`), 300 in the test and 3000 for this table: under 8 s in 98 of 100, 14.8 s at worst, when the way left had itself been broken seconds before and still counts as failed.

In the lab (`TestAChainSwitchesUnderATransfer`: 10 ms, 0.5% loss and 4 Mbit/s on every link, three runs), the longest time a running TCP transfer brought nothing: 2.7 to 5.0 s with the active entry killed (upload), 4.9 and 5.3 s with the entry cut from the relay behind it (download). Both transfers finished, and the chain was back on the first entry 22 to 31 s after it worked again. An idle device's capture held only its links' own probes.

## Won't handle
- Picking the fastest node (TP-352 does, for the entries) or spreading the load (`lowest-latency`, `spread`): the list is used in order. A node that is slow or loses packets but works is kept.
- A list at the exit: a chain has one exit, and waits for it.
- Something that only ever sends, with nothing coming back: it is probed for every few seconds while it sends. The probe is answered and nothing moves.
- A break further on that comes and goes: the earlier node is tried again 20 to 40 s after each failure, so at worst traffic stops for a few seconds that often.
- Paths written out one by one that give the two directions their alternatives in different orders (a list can't): both alternatives work, but traffic may change between them every 20 to 40 s.
- Two devices whose paths to one exit share a relay but not the nodes behind it: the relay has one next hop per exit for everybody, so while both send, the one with fewer nodes can lose 2 to 3 s every 20 to 40 s. Give every device the same lists.
- Nodes from before this change: an old exit doesn't answer probes, so a stream that nothing answers moves between entries. Update every node.
- A relay of the path that lies: it can keep the traffic or move it to the map's next path, as it could by dropping packets. It can't add a path.

## Done when
M3's own check: in the lab, on a bad network, killing the active entry of `ru-entries → nl-exit` moves traffic within 15 seconds and an open TCP connection keeps going. The same when the entry is up but the relay behind it is dead.

## Notes
- Needs probes through to the exit: today a node only notices its own neighbour dying.
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-031-hop-groups-failover.md`, `git show 6005a763:tickets/backlog/TP-033-m3-acceptance.md`. Where they differ, this ticket wins.

## Log
- 2026-10-10 created in backlog
- 2026-10-10 docs (TP-003 review): hop groups map onto first hops and route next hops
- 2026-10-10 docs (TP-006 review): notes from the path layer
- 2026-10-15 docs (backlog grooming): split note
- 2026-12-22 rewritten as one feature; absorbs TP-033
- 2026-12-23 backlog → in-progress — owner: agent-tp-031, branch: tp-031-chain-failover
- 2026-12-23 built: lists in a path, probes through to the exit, no way on said by relays; reviewed by two (Grok, go-paranoid): a relay with no way back to a probe's sender now says so too, and a leading end's failed hop comes back only by its own probe
- 2026-12-23 in-progress → review
- 2026-12-23 stopped for a moment as M3 work, then finished with the owner's yes
- 2026-12-23 review → done — merged; when no exit of a chain answers the chain stops (owner, 2026-12-23)
