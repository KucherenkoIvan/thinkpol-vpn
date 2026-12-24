---
id: TP-357
title: "A map that would cut a machine off isn't built"
milestone: M4
area: control-plane/devmap
stream: administration
repo: thinkpol-vpn
size: S
depends_on: [TP-356]
refs: [A5, docs/design/control-plane.md#the-signed-map]
owner: agent-cut-off-check
branch: tp-357-cut-off-check
---

## Goal
Once maps travel through the network itself, a map can also break the way the next one would take. The admin hears it while building the map, not when a machine is already gone.

## Decisions
- **Asked for by the owner** (2026-12-24): a safety net for a map that leaves the space in a state another map can't repair.
- The builder compares the new map with the last one it built. Every machine that is in both must still be reachable over addresses and secrets that are the same in both, and a map must be able to travel over those from any machine to any other. That covers getting this map and getting the next one.
- If one can't be reached, no map is written, and the message names the machine, the reason and what to do instead, for example:

  ```
  this map would cut off:
    phone   vps is its only server, and its address changes
            keep the old address too, remove it in the next map
  ```
- `-force` builds it anyway. Machines taken out of the spec are listed and stop nothing.

## Won't handle
- It compares maps and can't know whether an unchanged link works in practice: a laptop away from home whose only unchanged server is at home isn't noticed (TP-358).
- Servers never go back to an older map by themselves: whoever blocks a server for long enough would bring a removed device back.

## Done when
Moving a device's only server to a new address is refused with that message; with both addresses in the spec it builds, and the old one can go in the map after.

## Notes
- The file TP-356 adds (`link-secrets.json`) has the links' secrets by node id, nothing of their addresses, `reality` names or which end dials. The last map itself doesn't help: each section is sealed to its node. So the builder has to remember what it compares.
- The first build after this has nothing to compare with; that map goes by hand anyway (TP-356).
- A map travels between nodes that are WireGuard peers (TP-037), not between any two that are linked.

## Log
- 2026-12-24 created in backlog
- 2026-12-24 notes corrected after TP-356 was built: its file doesn't hold what a map is compared by
- 2026-12-24 backlog → in-progress — owner: agent-cut-off-check, branch: tp-357-cut-off-check (cut from the branch that has TP-356, which is in review)
