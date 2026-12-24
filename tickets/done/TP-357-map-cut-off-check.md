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
- What is compared is the last map built, not the one the nodes have: a map built only to try something, or one lost in a crash between writing the secrets and the map, counts.
- A machine still on the map before the last one isn't noticed: the second step of a move has to wait until everybody has the first.
- A server that was no device's peer in the last map, a spare exit for example, isn't named when this map puts it to use: it needs this one by hand, and until then doesn't answer the devices that are new to it. It is so with every new machine.
- When the space's own network changes, or another machine is given a machine's address, the advice to keep the address can't be followed as it stands: undo that change, or force the map.
- `link-secrets.json` edited by hand so that it still reads but the last map in it is incomplete: what is missing isn't compared.
- Of a server's `listen`, nothing is compared: a listener that moves while its endpoint stays looks like a forwarded port.

## Done when
Moving a device's only server to a new address is refused with that message; with both addresses in the spec it builds, and the old one can go in the map after.

## Notes
- The file TP-356 adds (`link-secrets.json`) has the links' secrets by node id, nothing of their addresses, `reality` names or which end dials. The last map itself doesn't help: each section is sealed to its node. So the builder has to remember what it compares.
- The first build after this has nothing to compare with; that map goes by hand anyway (TP-356).
- A map travels between a device and a server that are WireGuard peers (TP-037): servers never ask each other.

## Log
- 2026-12-24 created in backlog
- 2026-12-24 notes corrected after TP-356 was built: its file doesn't hold what a map is compared by
- 2026-12-24 backlog → in-progress — owner: agent-cut-off-check, branch: tp-357-cut-off-check (cut from the branch that has TP-356, which is in review)
- 2026-12-24 decided while building: one comparison of the last map with the new one covers both getting this map and getting the next. What it counts works whichever of the two maps each end has, so it still works once everybody has the new one, and the next build compares with that one.
- 2026-12-24 found while building: machines ask each other for maps at their IPv4 addresses in the space, and the builder gave those out by order in the spec, so taking one machine out moved all behind it. They now keep the last map's address; a map that still changes one is refused like any other cut.
- 2026-12-24 `-force` is on `dev map build` only. On `dev map rotate` it ends the old secrets early and nothing else: a rotation that would cut machines off is refused, the map is built first and rotated after.
- 2026-12-24 decided after the reviews: only a path between a device and a server counts as one a map travels over. So a map that takes a server's last device away is refused too, also when only a chain's change does it.
- 2026-12-24 in-progress → review — both reviews answered; lint, unit tests and the full lab pass. Not verified: a real network.
- 2026-12-24 review → done — merged to master after v0.4.0; lint, tests and the full lab pass on the merged code. Not on the live network yet
