---
id: TP-382
title: "One place works out the addresses of our links"
milestone: M5
area: agent, dataplane
stream: core
repo: thinkpol-vpn
size: S
depends_on: [TP-378, TP-379]
refs: [S4, docs/design/server-agent.md#server-agent-one-worker-per-space]
owner: agent-link-addresses
branch: tp-382-one-place-for-our-links-addresses
---

## Goal
The kill switch, a server's workers and the route table each work out which addresses the node's own links go to: `entries`, `dials` and `endpointsOf`. They skip programs, ports and invalid addresses differently. One function answers for all three, so they can't come to disagree: a difference is either an address let out that shouldn't be, or a link that can't connect.

## Decisions
- The owner, 2026-12-27: one of its own, right after the two tickets that add to it.
- It gives address, port, protocol and the way out (the uplink or the exit interface); each user takes what it needs. Learned addresses stay apart (Notes).
- The strictest of the three decides what is left out.

## Won't handle
- An endpoint whose `link_mtu` is too small for the overlay was still asked for the node's public address, for a `p2p` link. A server and a Mac's kill switch don't let that question out any more. Without a STUN server in the map or another server to ask, that `p2p` link doesn't open.
- An endpoint by the exit interface that its transport refuses: a peer that offers that very address and port for a `p2p` link gets one by the uplink, and so sees the server's own address. It always did with any other port.

## Done when
There is one function, the three are gone, and a table test covers it with a program's endpoint, no port and an exit interface. The kill switch, relay and direct way labs pass.

## Notes
What each of the three did with an endpoint of the section:

| An endpoint | kill switch (`entries`) | worker (`dials`) | routes (`endpointsOf`) | now, all three |
|---|---|---|---|---|
| a program's | out | out | out | out |
| of an unknown transport | **let out** | out | out | out |
| by the exit interface, there is one | – (devices have none) | in, marked | in | in, marked |
| by the exit interface, there is none | **let out** | out | out | out |
| without an address (`p2p`) | out | out | out | out |
| with an address but no port | **let out** | out | out | out |
| at `0.0.0.0` or `::` | **let out** | **let out** | out | out |
| its transport refuses: credential, settings, shaping | **let out** | **let out** | out | out |
| too small a `link_mtu` for the overlay | **let out** | **let out** | out | out |
| on a link to no node, or to itself | **let out** | **let out** | out | out |

- The routes were the strictest in every row, as they were made from what the engine dials. So `DialedEndpoints` is made from that too, and no link can miss an address left out now: none was ever dialed there (the one other use is in "Won't handle"). What changes is only that, with the kill switch in place, other programs don't reach such an address any more either, unless another endpoint of the links is at it.
- Learned addresses are left out. They don't come from the section but from a running `p2p` link's grant, with a source port and an end, and have a type and a path of their own to each of the three: joining them would add code. The map's STUN servers and Nostr relays aren't in it either: they are no links, and only a worker's dials and a Mac's learned ways have them.
- A server a member turned off (TP-390) is as before: each caller passes the section it always did. The routes get the one the engine dials, without that server; the kill switch gets the whole one, so it still lets that server's address out.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress — owner: agent-link-addresses, branch: tp-382-one-place-for-our-links-addresses
- 2026-12-27 in-progress → review — reviewed once by two reviewers, answered. `make lint`, `make test` (Linux and macOS) and the lab tests of the kill switch, routes, container relay, exit interface, `p2p`, meeting places and picks pass on 9fb87786, with TP-390 in it; the full lab was not run. For the owner: a learned address isn't in the function, against "Done when" (Notes)
- 2026-12-27 review → done — merged; learned addresses stay apart, and a server that is off is let out by the kill switch as before
