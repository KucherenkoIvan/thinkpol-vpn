---
id: TP-348
title: "An exit sends members' traffic out by an interface you name"
milestone: M3
area: agent/supervisor
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [R1, docs/design/security.md#where-the-servers-stand]
owner: agent-tp-348
branch: tp-348-exit-interface
---

## Goal
A server's owner names a network interface, such as a WireGuard tunnel to another provider, and members' internet traffic leaves the exit only by it. Sites then see that provider's address, so an app that reports the exit's address gives away nothing about the space, even where one server is both the entry and the exit.

## Decisions
- One new setting, `server.egress.interface`. Left out, nothing changes. It holds for every space on the server (owner, 2026-12-23).
- thinkpol neither creates nor configures the interface and knows no provider: `wg-quick` or any other program does (owner, 2026-12-23).
- While the interface is missing or down, members' internet traffic is refused. It never leaves by the server's own address, connections already open included.
- The exit's DNS questions for members go the same way: some resolvers pass the asker's network on, and an app can read it there.
- Links to other servers keep the normal uplink.

## Won't handle
- Creating the interface, signing up with a provider, or renewing an account.
- A provider that stops answering while its interface stays up: traffic stops, and the status doesn't say why.
- Choosing the interface by site or by space.
- An interface that needs a gateway (Ethernet, not WireGuard or TUN): refused, with the problem `uplink_unusable`.
- With `isolation: supervisor`, a member reaching the very address, port and protocol of a server this exit links to: refused. In the milliseconds after the map names a new such server, a packet to it may still go by the normal uplink.
- With `isolation: container`, a resolver (`dns_upstream`) on the container's own network: not asked, members' names don't resolve.
- After `thinkpol service uninstall`, which takes the firewall away too, the server may answer with a reset what a site still sends to a connection that was open.
- Something else on the server writing to thinkpol's routing table again and again: members stay refused, and the agent retries as often as the table changes.

## Done when
In the lab, a site sees the provider's address for a member's traffic and never the exit's. With the interface taken down in the middle of a download nothing of the member's leaves by the exit's own uplink, the status says what is missing, and it works again when the interface is back.

## Log
- 2026-12-23 created in in-progress — owner: agent-tp-348, branch: tp-348-exit-interface; asked for by the owner
- 2026-12-23 in-progress → review — built; both reviews answered (two holes closed: a stopped agent let the server answer sites by its own uplink, and a member's packet to a linked server's own endpoint left as the link's). The full lab run had one failure, a browser that has no thinkpol in its path and timed out on a busy machine; it passes alone. Not verified: a real provider, and the runbook's recipe for moving the interface into a Docker container
- 2026-12-23 review → done — merged
