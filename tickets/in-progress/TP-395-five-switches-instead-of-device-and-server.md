---
id: TP-395
title: "Five switches instead of device and server"
milestone: M5
area: netmap, agent, admin app
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-383, TP-394, TP-398]
refs: [A4, N8, docs/design/nodes.md#what-follows-from-the-switches]
owner: "agent-five-switches"
branch: "tp-395-five-switches"
---

## Goal
A node is no longer a device or a server. Ingress, relay, egress, LAN and tunnel say all there is to say, in the map, the space's file, `config.json`, the commands, the apps and the docs.

## Decisions
- The owner approved [the design](../../docs/design/nodes.md), 2026-12-27. What it says follows from the switches replaces every question for the kind.
- `kind` goes from the map and from `spec.yaml`, `mode: server` from `config.json` and `-mode`. `isolation` says that a node runs closed off and only serves; without it a node runs as a member's machine does today.
- `config.json` allows ingress, relay and egress as it does today, for any node. A new file allows none.
- The status names the nodes a member picks transports for **entry nodes**, not relays.
- What can't run yet is refused where the map is built, with the reason: ingress by `udp` or `reality`, relay or egress on a node that doesn't run closed off, and LAN or tunnel on one that does.
- Nothing old is understood any more: the owner updates all nodes together.

## Won't handle
- Anything a node couldn't do before: TP-396 and TP-063 add that.
- The admin app's pages beyond what the word `kind` forces: they are being redesigned.

## Done when
No code asks for a node's kind. A space of the same machines behaves as before in the full lab, with sections that name nobody to a node that only serves. A map that asks for what can't run yet is refused with its reason.

## Notes
- Three repositories change together: thinkpol-vpn, thinkpol-admin, thinkpol-tray.

## Log
- 2026-12-27 created in backlog, the owner approved the design
- 2026-12-27 backlog → in-progress — owner: agent-five-switches, branch: tp-395-five-switches
