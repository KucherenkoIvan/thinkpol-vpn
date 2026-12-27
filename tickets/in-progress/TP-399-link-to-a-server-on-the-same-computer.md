---
id: TP-399
title: "A link to a server on the same computer comes up again"
milestone: M5
area: agent
stream: core
repo: thinkpol-vpn
size: S
depends_on: [TP-388]
refs: [docs/design/routing.md#overlay-only-routes]
owner: orchestrator
branch: tp-399-link-to-a-server-on-the-same-computer
---

## Goal
A device in LAN mode has no link to a server that runs on the same computer, for example in a container with a published port. Since TP-388 its socket is bound to the network card, while Linux carries what goes to the machine's own address over loopback, so the server's answers never reach the socket. Seen on a real machine after an update.

## Decisions
- A link to one of the machine's own addresses isn't bound. Such packets never leave the machine, so no route or other VPN can take them. The mark stays, for the kill switch.
- The same on every system, though only Linux needs it.

## Won't handle
- p2p between a device and a server on one computer: the other transports work there.

## Done when
In the lab, a socket of a link reaches a server on the node's own address and gets its answer, over IPv4 and IPv6.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress, owner: orchestrator, branch: tp-399-link-to-a-server-on-the-same-computer
