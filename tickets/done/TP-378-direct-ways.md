---
id: TP-378
title: "Devices use a direct way to a server behind a home router"
milestone: M5
area: agent, supervisor, builder, lab
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-377]
refs: [N4, S4, docs/design/overlay.md#direct-paths-hole-punching]
owner: agent-direct-core
branch: tp-378-direct-ways
---

## Goal
With `direct` in a link's transports, a device's traffic to that server and to everything behind it goes straight there, and falls back to the relay when that fails. The member does nothing.

## Decisions
- Direct ways are on where the space's admin lists `direct` for a link, and nowhere by default: they show each end the other's real address, and the provider unknown UDP between two homes.
- The two ends exchange addresses over the overlay service that already hands out maps and lists, so nobody in between reads them. A machine answers only one the map gives it a `direct` link with.
- An address learned from the far end never becomes a way out for other programs. Only thinkpol's own socket uses it; UDP only, no port below 1024, none of the space's or the machine's own networks, a handful at a time, gone with the attempt or the link.
- A server's worker still can't reach addresses of its choosing at will: the supervisor grants the learned ones, checks them the same way and limits how many and how often.
- In LAN mode beside another VPN the direct link leaves by the physical network too.

## Won't handle
- With the kill switch on and allow-LAN off the router isn't asked for a port.
- Two devices with each other: the next ticket.
- A link that is open when the kill switch goes on, or allow-LAN off, keeps renewing the port it has at the router until it ends.
- While a server holds a direct way, its members can't send to that address and port through it, even where it lets them out: they would look like the worker.
- When the kill switch or the route for a learned address can't be put in place on a Mac, or a Linux machine's interfaces change while they are read, the attempt fails and the next one tries again.

## Done when
In the lab, with two home routers behind one provider's NAT and with two providers: a device reaches a server behind the other router directly; a download through it doesn't touch the relay; cutting the direct way moves traffic to the relay within the time any dead link takes, and it comes back later; with the kill switch on nothing else gets out by the learned address; and a server's worker can't send to an address it wasn't granted.

## Log
- 2026-12-27 created in in-progress, owner: agent-direct-core, branch: tp-378-direct-ways
- 2026-12-27 in-progress → review — in the lab, with one provider's NAT and with two: the direct way opens, a download stays off the relay, a cut moves the traffic to the relay in 4 to 5 s and it is back about 30 s after the way is; nothing else leaves by the learned address with the kill switch on. Both reviews answered; the one leak they found, a member using a grant of the server, is closed and tested. make lint, make test and the full lab pass. Not verified: a real home router, a real Mac (pf's rule by user, the scoped routes) and Windows
- 2026-12-27 merged with TP-379: a learned address leaves by the uplink or not at all, and one that a link dials by the exit interface is refused, or taken back when a later map brings the dial. make lint, make test and the full lab pass on the merged state
- 2026-12-27 review → done
