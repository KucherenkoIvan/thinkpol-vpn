---
id: TP-400
title: "The app shows open links between devices"
milestone: M5
area: desktop app
stream: clients
repo: thinkpol-tray
size: S
depends_on: [TP-381]
refs: [docs/design/desktop-client.md#the-desktop-app]
owner: "agent-tp-400"
branch: "tp-400-direct-links-in-the-app"
---

## Goal
The app's window lists the servers this machine is linked to. A `p2p` link to another device doesn't show at all, though it carries the traffic between the two (owner, 2026-12-27: "this connection isn't visible in the tray app"). It gets a row of its own.

## Decisions
- "Connections" lists the servers as today, and below them every device there is an open link to: its name, the green dot, and what a server's row says of its link (`p2p, 7 ms`).
- Such a row has no picker: two devices have only `p2p`.
- A link that closes takes its row away. It is there only while the two talk.
- The app works it out from the status as it is: `data_plane.neighbors` that aren't in `relays`, with their names from `data_plane.peers`. The service doesn't change.

## Won't handle
- Devices without an open link: whether one is reachable isn't known without asking it.
- A new server whose link comes up while its map is still being applied: it may show as a device until the next status, about a second.
- A row that comes or goes moves "This Mac" under it, as a line about a problem does: a click at that very moment may land on the switch beside.

## Done when
With a stand-in status that has a link to a device, the window shows the row; when the link goes, the row goes, and the pickers of the servers stay as they were.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress — owner: agent-tp-400, branch: tp-400-direct-links-in-the-app (the same name in thinkpol-tray)
- 2026-12-27 checked in the window against the stand-in: the row comes and goes, and an open server's menu and the sheet of addresses stay open when it comes
- 2026-12-27 in-progress → review — reviewed by Grok and go-paranoid, no defect found; lint and tests pass
- 2026-12-27 review → done — merged to master in both repositories
