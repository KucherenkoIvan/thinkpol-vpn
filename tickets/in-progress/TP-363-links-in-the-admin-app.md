---
id: TP-363
title: "The admin makes links and approves machines"
milestone: M4
area: control-plane
stream: administration
repo: thinkpol-admin
size: M
depends_on: [TP-039, TP-361]
refs: [A1, D7, docs/design/control-plane.md#a-device-joins-by-a-link]
owner: agent-links
branch: tp-363-links
---

## Goal
The admin's half of joining, as commands first: make a link, see who asked and with which code, approve or decline.

## Decisions
- The design is [A device joins by a link](../../docs/design/control-plane.md#a-device-joins-by-a-link) (owner, 2026-12-24).
- `tpol-admin link new <name> -via <server>`, `link list`, `approve`, `decline`. Each sends a map at once with only that change in it.
- The admin sees what the machine sent: name, system, version, and its two switches, overlay and tunnel (owner, 2026-12-24). The name and the switches can be changed while approving.
- **Overlay** on gives the machine paths to the other machines and them to it; off, it is nobody's peer. **Tunnel** on gives it the space's default exit; off, no way to the internet.

## Won't handle
- The pages: with the canvas on a real space (TP-042).

## Done when
In the lab the commands take a machine from a link to connected, with nobody copying a file.

## Log
- 2026-12-24 created in backlog
- 2026-12-24 docs: the owner's two switches (overlay, tunnel)
- 2026-12-24 backlog → in-progress — owner: agent-links, branch: tp-363-links (from TP-039's branch, for its contract)
