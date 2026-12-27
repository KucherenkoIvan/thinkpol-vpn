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
A device in LAN mode has no link to a server that runs in a container on the same computer with a published port. The published address is the computer's own, and Linux rewrites the packets' destination to the container's. Since TP-388 the link's socket is bound to the network card, so Linux sends the rewritten packets out of the card, where nobody has that address. Seen on a real machine after an update.

## Decisions
- On Linux a link to one of the computer's own addresses isn't bound. The mark stays.
- macOS and Windows keep the binding: only Linux needs this, and an unbound socket there could follow another VPN's route once the address changes.

## Won't handle
- Another VPN whose rules take the container's address as well: no link, as for any other program.
- p2p between a device and a server on one computer: the other transports work there.

## Done when
In the lab, a link's socket reaches a server behind a published port of the same computer and gets its answer, over TCP and UDP.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress, owner: orchestrator, branch: tp-399-link-to-a-server-on-the-same-computer
- 2026-12-27 review: go-paranoid found nothing in the code, and three docs that said every link is bound; Grok found that an unbound socket on macOS and Windows could follow another VPN after a change of address. Both fixed.
- 2026-12-27 in-progress → done. Merged.
