---
id: TP-379
title: "A server's link to the next server can leave by its exit interface"
milestone: M5
area: supervisor, netmap, builder
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [S4, docs/design/security.md#where-the-servers-stand]
owner: agent-link-interface
branch: tp-379-link-by-exit-interface
---

## Goal
In a chain, whoever watches a server's network sees which server it passes traffic on to. With this, the link to the next server goes through the interface the exit traffic can already use (`server.egress.interface`, such as a tunnel to another provider): the first server's network shows only that provider, and the next server never sees the first one's address.

## Decisions
- The owner, 2026-12-27: "let's do it".
- Per link and transport, in the map, because the order in a link's list already says what goes first and what takes over: a link can go through the interface first and directly as the fallback, or only through it, which then stops when the interface is gone.
- thinkpol neither makes the interface nor knows who is behind it.
- Off unless the admin says so. Devices: not now.

## Won't handle
- Whoever sees both ends, the provider behind the interface included, can still match time and size of the traffic.
- The same address, port and protocol both through the interface and directly in one link: refused by the builder, the kernel couldn't tell them apart.
- `supervisor` mode, a map that moves a `udp` endpoint from the uplink to the interface: what the next server still sends to the old address in the round trip after that is answered with ICMP "port unreachable" by the uplink. It says nothing that the packets it answers, on the same network, don't.

## Done when
In the lab, a server with the setting reaches the next one through the interface: nothing goes to the next server's address by the normal uplink, also in the moment the interface goes away, and the fallback takes over where the link has one. Members' traffic and other links go as before. On a server without the interface that way isn't tried and the status says why.

## Log
- 2026-12-27 created in in-progress, owner: agent-link-interface, branch: tp-379-link-by-exit-interface
- 2026-12-27 `Endpoint.by_exit_interface` in the map, `by_exit_interface` beside a link's transports in the builder's spec. A section with one needs reader 3, so an older server refuses that map instead of dialing by its uplink; the others' sections stay at reader 2. A server without `server.egress.interface` skips the endpoint. A marked dial has a rule to the interface's table and an accept out of the interface alone; workers get their config after the rules. In container mode the kernel's own last packets of a connection are held to the interface by a conntrack mark.
- 2026-12-27 decided here: a transport's program can't leave by the interface (it runs as another user, by the uplink), so the builder refuses it; the builder refuses `udp` by the interface without `link_mtu`, whose size nothing else could tell; `udp` through a 1420 or 1280 interface leaves no room for IPv6 in the space, which the docs say.
- 2026-12-27 review (Grok, go-paranoid): fixed: members' packets to a marked endpoint are refused in `supervisor` mode like those to any dial's; `link_mtu` must be on the dialing server; a comment. A map that takes the mark off lets the link go by the uplink at once, as that map says.
- 2026-12-27 review → done, merged: lint, unit tests and the full lab pass on the branch
