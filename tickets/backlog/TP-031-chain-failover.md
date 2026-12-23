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
owner: ""
branch: tp-031-chain-failover
---

## Goal
A chain's entry and its middle hops can be a list of nodes. When one dies, traffic moves to the next one and open connections survive.

## Decisions
- Nothing yet.

## Won't handle
- Picking the fastest node or spreading the load (`lowest-latency`, `spread`): the list is used in order.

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
- 2026-12-23 in-progress → backlog: M3 work, started too early. The code is on branch tp-031-chain-failover (c0a0f78f), built and reviewed once, its last fixes not re-checked
