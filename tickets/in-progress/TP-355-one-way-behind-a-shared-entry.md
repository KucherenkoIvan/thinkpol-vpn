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

## Done when
Such a map is refused with a message that says what to change. Every map in the lab, in the reference and in the tests still builds, except one that has this very fault.

## Notes

## Log
- 2026-12-23 created in progress, from the gate's findings — owner: agent-tp-355, branch: tp-355-shared-entry-check
