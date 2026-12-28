---
id: TP-420
title: "A space sets which apps of a phone use the tunnel"
milestone: M5
area: control-plane, mobile
stream: clients
repo: thinkpol-vpn
size: L
depends_on: [TP-414, TP-415]
refs: [R10, docs/design/configuration.md#defaults-from-the-space]
owner: agent-apps
branch: tp-420-apps
---

## Goal
On Android only the apps on a list use the tunnel. The space sets the list, and the phone's member can change it for their phone.

## Decisions
- Owner, 2026-12-23 and 2026-12-24 (PRD R10): a list of the apps that use the tunnel, every other app stays outside. No use of Android's own "Block connections without VPN", which would leave the others with no network.
- The list is one more default from the space, with the phone's own value ahead of the space's. No list means every app.
- The app's page *Apps* lists the installed apps, the picked ones first, with the space's list ticked until the member changes it.
- An app outside the list can still bind to the tunnel's interface by itself. thinkpol asks Android who owns a flow and drops what such an app sends, and what nobody owns.
- A change of the list makes a new TUN, as a change of the split tunnel does.
- Computers don't have it, and say nothing about it.

## Won't handle
- Rules per app beyond "through the tunnel or not".
- That an app sees that a VPN is on.
- What Android names no owner for, while there is a list: an app's pings, datagrams larger than the MTU, TCP bound to the interface by its name, and names with a private DNS provider set by name (package `mobile/android`, `flows`).
- A key in `config.json`: nobody can write that file on a phone.
- One phone that gets every app from the space while the space has a list.

## Done when
In the emulator, with a list of one app: this app comes out at the exit, another one directly, and the other one bound to the tunnel's interface gets nothing. The list set in the admin app arrives with the map, and the phone's own list goes ahead of it.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-apps, branch: tp-420-apps
