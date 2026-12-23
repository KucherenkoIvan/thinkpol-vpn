---
id: TP-355
title: "A map in which two devices' chains cut each other off is refused"
milestone: M3
area: control-plane/devmap
stream: administration
repo: thinkpol-vpn
size: S
depends_on: []
refs: [docs/design/overlay.md#data-plane-every-node-one-binary]
owner: agent-tp-355
branch: tp-355-shared-entry-check
---

## Goal
An admin who writes chains that can't work side by side hears it when they build the map, not from two members whose internet comes and goes.

## Decisions
- **The case** (found by reading, at v0.4.0's gate): `[phone, entry, m1, exit]` and `[laptop, entry, m2, exit]`. The entry keeps one next server toward the exit for everybody. While it is m1, the laptop's packets reach m1, which has no route back to the laptop and drops them as forged. The laptop's probes then turn the entry to m2, and the phone is the one cut off.
- `thinkpol dev map build` refuses it, and says which two paths and which server. The map's reference already asks for the same lists behind a shared relay; now it is checked.
- The rule: every next server a relay may pick toward a node must know the way back to everybody whose path goes through that relay to that node.
- It isn't solved by giving m1 and m2 routes to both devices: a device's traffic would take servers its admin didn't choose for it.

## Won't handle
- A node doesn't check it again when it reads a map: only the builder makes maps.
- A next server that knows the way back, but not through the relay that asked, is accepted: it passes packets on. It answers that relay's probes with "no way", though, so when a link behind the servers breaks as well, such a relay may pick the wrong one for a while. The reference's own map is of this kind.
- One fault is reported at a time. Where the packets are dropped two borrowed servers further on, the message may speak of a shared server the two paths don't have; the servers and lines it names are right.

## Done when
Such a map is refused with a message that says what to change. Every map in the lab, in the reference and in the tests still builds, except one that has this very fault.

## Notes

## Log
- 2026-12-23 created in progress, from the gate's findings — owner: agent-tp-355, branch: tp-355-shared-entry-check
- 2026-12-23 `dev map build` follows each path's packets, both ways, through every next server the relays may pick, and refuses the map when one of those has no route back to where they come from. The message names both paths with their lines, the relay and the server that drops. A server that is only linked to a device is refused too, unlike the relay's own check: a relay knows a neighbour only once it has connected.
- 2026-12-23 in-progress → review — reviewed by go-paranoid and Grok. Fixed: a working map was refused where a path's end also relays toward the other end; a link counted as a way back; tests pinned the message's wording. Added to "Won't handle": probes over another way back, the message's advice in a rare case. `make lint`, `make test` pass and every map in `lab/maps` builds. Not run: the full lab.
- 2026-12-23 review → done — merged
