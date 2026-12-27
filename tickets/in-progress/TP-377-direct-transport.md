---
id: TP-377
title: "`direct`: two machines behind NATs open a UDP way to each other"
milestone: M5
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: L
depends_on: []
refs: [N4, docs/design/overlay.md#direct-paths-hole-punching]
owner: agent-direct-transport
branch: tp-377-direct-transport
---

## Goal
A device away from home reaches a server that sits behind a home router without passing the public server in between. The new transport `direct` opens the way; TP-378 connects it to the rest.

## Decisions
- `direct` is a transport like the others, with no address in the map. Its place in a link's list says when it is tried, and the others stay the fallback. Nothing in the path layer knows about it (orchestrator, 2026-12-27).
- Both ends are told of each other through the tunnel that already works by another way, with a secret for this one attempt. Then both send, and the first packet that proves the secret opens the way. What runs over it is `udp`, unchanged on the wire.
- A machine learns its address as the internet sees it from the space's own servers: one small sealed question to a server's `udp` listener, one answer. It opens and moves no link (owner, 2026-12-27).
- The machine's own router is asked by UPnP to open the attempt's port, for as long as the attempt or its link lives (owner, 2026-12-27).
- Each attempt has a socket of its own on the physical network, outside the tunnel.

## Won't handle
- Both ends behind NATs that use another port for every destination: they stay on the relay.
- IPv6: both ends keep their other ways.
- A machine that dies without closing leaves the router's port open: for the rest of its hour, or for good at a router that takes only mappings without an end.
- Two networks on which the machine and the router have the same addresses count as one: after failures on the first, `direct` waits up to half an hour on the second.
- A link whose far end changed its address more than a few times dies, and is dialed again.
- Two devices with each other: next, with the same code; nothing here may assume the far end is a server.

## Done when
With simulated NATs in tests: a way opens between two ends that each let in only addresses and ports they sent to; with loss; when only one end's router lets strangers in and the other's address isn't known; and not at all, within seconds and without anything left over, when nothing can work. Wrong or late packets from strangers change nothing.

## Log
- 2026-12-27 created in in-progress, owner: agent-direct-transport, branch: tp-377-direct-transport
