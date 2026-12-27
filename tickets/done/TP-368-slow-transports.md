---
id: TP-368
title: "A transport may be slow and may have no address"
milestone: M4
area: dataplane/path
stream: transports
repo: thinkpol-vpn
size: M
depends_on: []
refs: [docs/design/path-liveness.md#busy-links, docs/design/link-health.md#the-plugin-interface]
owner: agent-tp-368
branch: tp-368-slow-transports
---

## Goal
Core carries traffic over a transport that needs seconds for an answer and that neither end can dial at an IP address. Today the map refuses it, and its links are declared dead every minute or two.

## Decisions
- **Two timings per transport, as settings** (owner, 2026-12-26: "proper constants for configurations"): `wakeup_limit_seconds` (name by the owner), how much longer than usual an answer may take, a whole number of seconds, at most 30; and `idle_check`, how often an idle link is checked, a range `min` to `max`, at most 10 minutes. They are keys under `transports.<name>` in the config, beside `redial`, with bounds and defaults like every other key. The defaults are named constants that each transport declares in one place: `udp` 0 s and 5 to 14 s, `reality` 0 s and 8 to 24 s, as today. The table of idle times by transport name in core goes away.
- **Whether core believes a link is alive stays core's own judgement,** by the answers it gets. The transport only says what is normal for it.
- **An endpoint and a listener may have no address.** The transport's own check decides whether it can do without; `udp` and `reality` still refuse.
- **The map's order of endpoints alone says what is tried first and what last** (owner, 2026-12-26). A transport has no say in it. Going back to an earlier endpoint works as today: at once when the network changes, otherwise up to 5 minutes apart.
- **Transports are named freely in the config,** not one field each. An unknown name is refused with the names that exist.
- **The builder takes a transport it doesn't know:** name, no address, settings passed on unread, in the place where the spec lists it. (thinkpol-admin, same ticket.)

## Won't handle
- Joining a space over such a transport, and showing it on the canvas.
- Names: core still looks none up. A transport takes addresses from its settings.
- WireGuard gives up on an answer after 5 s: a transport slower than that never connects.
- A silent link when there is no other: decided after the phone's nights (TP-364).
- A server behind the supervisor opens only listeners whose transport the supervisor can route (`PacketRoutable`, `StreamRoutable`): any other is refused, and the apply retried. TP-369 says how such a transport listens.
- The kill switch and a worker's isolation let out only the map's addresses. A transport that dials an address of its settings itself is blocked there, so nothing leaks: TP-369.
- Behind a relay, packets unanswered for 5 to 8 s move to another first hop, if there is one, whatever the wakeup limit.

## Done when
- Two nodes over a test transport with answers of 0.8 s, now and then 3 s, keep their link through 20 minutes of idling and of traffic (simulated clock).
- With the slow transport listed last, traffic moves to it when the fast link dies and back when that returns, and nothing is lost in the change back.
- Both timings can be set in the config and are checked there; a wrong value names its bounds.
- `udp` and `reality` behave as before: their liveness tests pass unchanged.

## Notes
- Tried on a throwaway branch: about 20 lines in the map's checks, `paths.go`, `path/node.go` and the answer's time limit got two nodes talking over such a transport. With 8 s more patience an idle link never died in 20 runs of 20 minutes; with today's timing it died 10 to 23 times in each.
- First of three: TP-369 runs transports as separate programs, TP-370 installs and removes them.

## Log
- 2026-12-26 created and approved (owner)
- 2026-12-26 backlog → in-progress — owner: agent-tp-368, branch: tp-368-slow-transports
- 2026-12-26 the owner went through the design: timings are settings, the map's order decides, no "last resort"
- 2026-12-26 the owner agreed to the rest, going back to an earlier endpoint as today included
- 2026-12-26 in-progress → review — both reviews answered; lint and unit tests pass; the lab hasn't run on this branch
- 2026-12-27 in the lab, in TP-369's and TP-370's tests: links over `reality` and over a plugin come up and stay up. The full lab runs once this is joined with the desktop app's branch
- 2026-12-27 review → done, merged: lint, unit tests and the full lab pass
