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
- **The transport says three things about itself,** and core caps the first two: how long an answer may take (at most 30 s), how rarely an idle link is checked (at most 10 minutes), and whether it is a last resort. The table of idle times by transport name in core goes away: `reality` and `udp` say theirs too.
- **Whether core believes a link is alive stays core's own judgement,** by the answers it gets. The transport only says what is normal for it.
- **An endpoint and a listener may have no address.** The transport's own check decides whether it can do without; `udp` and `reality` still refuse.
- **A last resort is tried after everything else,** whatever the map's order. While it carries the traffic, the other endpoints are tried again at least once a minute, not up to 5 minutes apart.
- **Transports are named freely in the config,** not one field each. An unknown name is refused with the names that exist.
- **The builder takes a transport it doesn't know:** name, no address, settings passed on unread. (thinkpol-admin, same ticket.)

## Won't handle
- Joining a space over such a transport, and showing it on the canvas.
- Names: core still looks none up. A transport takes addresses from its settings.
- WireGuard gives up on an answer after 5 s: a transport slower than that never connects.
- A silent link when there is no other: decided after the phone's nights (TP-364).

## Done when
- Two nodes over a test transport with answers of 0.8 s, now and then 3 s, keep their link through 20 minutes of idling and of traffic (simulated clock).
- A fast link that comes back carries the traffic again within 90 s, and nothing is lost in the change.
- `udp` and `reality` behave as before: their liveness tests pass unchanged.

## Notes
- Tried on a throwaway branch: about 20 lines in the map's checks, `paths.go`, `path/node.go` and the answer's time limit got two nodes talking over such a transport. With 8 s more patience an idle link never died in 20 runs of 20 minutes; with today's timing it died 10 to 23 times in each.
- First of three: TP-369 runs transports as separate programs, TP-370 installs and removes them.

## Log
- 2026-12-26 created and approved (owner)
- 2026-12-26 backlog → in-progress — owner: agent-tp-368, branch: tp-368-slow-transports
