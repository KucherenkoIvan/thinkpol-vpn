---
id: TP-396
title: "Any node can be an entry and a relay, by p2p"
milestone: M5
area: agent, dataplane
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-395]
refs: [N8, docs/design/nodes.md#processes]
owner: "claude"
branch: "tp-396-ingress-by-p2p"
---

## Goal
A computer at home, Linux, macOS or Windows, lets other nodes of its space in and passes their traffic on, while its member goes on using it. A space with no rented server works well then: a node needs a `p2p` link to one that relays, not to each other node.

## Decisions
- The owner, 2026-12-27, [step 2 of the design](../../docs/design/nodes.md#steps).
- Ingress on such a node is by `p2p` alone, so no process of its own and no public port.
- Its machine's owner allows ingress and relay in `config.json`, as on any node.
- A node that lets others in keeps its ways open while nobody talks, as a server's `p2p` does today: others have to find it at any time. One that doesn't stays silent.
- What it passes on never reaches its own programs or its home network, and is counted in the status as others' traffic.
- While its member picks Disconnect, it serves nobody.

## Won't handle
- Egress on such a node: set aside until the owner asks (step 4).
- A map that turns ingress on doesn't open again the last ways of links that closed before it: the meeting place finds those.
- Joining a space without a public node by a link: the first map of a second machine comes as a file.
- A laptop that sleeps: its neighbors use another way, or wait.

## Done when
In the lab, two nodes behind home routers of two providers reach each other through a third one at home that has LAN on, without any server, and with the kill switch on nothing else leaves any of them. The third one's member notices nothing but the traffic. Switched off in its `config.json`, it relays nothing and says so.

## Log
- 2026-12-27 created in backlog, the owner approved the design
- 2026-12-28 backlog → in-progress — owner: claude, branch: tp-396-ingress-by-p2p
- 2026-12-28 built in both repositories. In the lab (three homes, two providers, delay, loss, 20 Mbit/s): the two reach each other 14 to 17 s after the start, 24 to 29 s after the third one's Connect; of a full link the third one's own traffic gets 54 to 70 %. Decided on the way:
  - Relay on a member's computer needs LAN or tunnel on; with both off it is still a mismatch. Egress and public ports stay refused there.
  - A `config.json` that doesn't list ingress refuses relay too on such a node, whatever the map says of ingress: its `p2p` links to those it talks to need no ingress and would carry others' traffic.
  - A computer with ingress on is treated as one that is always there: its links stay, others look for it at the meeting place and ask it for the map, and it listens at the meeting place while one of them is missing. It hands on maps, not lists.
  - In the builder a `p2p` link is enough by itself where STUN and Nostr are on, one end has ingress on or runs closed off, and the two have a path to each other. Such ways don't count in the check that a new map cuts nobody off.
  - Its own packets and others' share each link's one queue, with nothing new to order them: measured, it gets its share.
  - `thinkpol status` has a line `relayed:`, and `status -json` the counter `path.forwarded_bytes`.
- 2026-12-28 reviewed once by two reviewers, findings answered. Fixed: two linked home relays each took the other for a tunnel to a third node that neither had found, and never looked at the meeting place (a tunnel that brings no answer now counts as none, so a node whose far end is off asks there too, ever more rarely); the refusal of relay went by the map's ingress; the health said `ok` with a neighbor's only path down; the builder let a space without a server have lists, which nobody would hand on.
- 2026-12-28 in-progress → review — two home relays find a third node in the lab too, 1.5 min after it is switched on. thinkpol-admin's branch of the same name is merged with this one
- 2026-12-28 the full lab failed once in `TestNodesMeetWithoutTheirServers`, 30 s being too short where a dial begins while the link to a dead relay still seems up. The 15 s before the meeting place now count from the question that got no answer, 5 s sooner, and the test waits 45 s
- 2026-12-28 merged with TP-386: which neighbors may be out of reach without a problem is a rule of `internal/agent/domain`, the rest is in `adapters/engine`; nothing behaves differently
- 2026-12-28 review → done: merged. The full lab ran on 7092be86; only two ticket files came after
