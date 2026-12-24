---
id: TP-358
title: "A machine that lost contact finds a newer map by itself"
milestone: later
area: netmap
stream: administration
repo: thinkpol-vpn
size: M
depends_on: [TP-037, TP-357]
refs: [A5, docs/design/control-plane.md#the-signed-map]
owner: ""
branch: ""
---

## Goal
A machine whose map leads nowhere any more (its server moved, or a valid map had a mistake in it) gets back into the network without anybody carrying a file to it.

## Decisions
- Not needed now, a good improvement later (owner, 2026-12-24): the machine asks the controller or other nodes.
- Servers don't go back to an older map by themselves (TP-357).

## Done when
To be designed with the owner first.

## Notes
- One way: when nothing in the new map connects for some minutes, the machine also tries the links of the last map that worked, only to look for a newer one.

## Log
- 2026-12-24 created in later, at the owner's request
