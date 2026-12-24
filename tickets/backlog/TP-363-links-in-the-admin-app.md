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
owner: ""
branch: ""
---

## Goal
The admin's half of joining, as commands first: make a link, see who asked and with which code, approve or decline.

## Decisions
- The design is [A device joins by a link](../../docs/design/control-plane.md#a-device-joins-by-a-link) (owner, 2026-12-24).
- `tpol-admin link new <name> -via <server>`, `link list`, `approve`, `decline`. Each sends a map at once with only that change in it.
- The admin sees what the machine asked for: its name, system, and whether all its traffic should go through the space. The name can be changed while approving.
- A machine that wants all its traffic in the tunnel gets the space's default exit; one that doesn't gets paths to the other machines alone.

## Won't handle
- The pages: with the canvas on a real space (TP-042).

## Done when
In the lab the commands take a machine from a link to connected, with nobody copying a file.

## Log
- 2026-12-24 created in backlog
