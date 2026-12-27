---
id: TP-049
title: "The desktop app on the Mac"
milestone: M5
area: thinkpol-tray
stream: clients
repo: thinkpol-vpn
size: L
depends_on: []
refs: [D2, D3, D4, D7, D9, D10, docs/design/desktop-client.md#the-desktop-app]
needs_human: macos
owner: agent-mac-app
branch: tp-049-mac-app
---

## Goal
Members use thinkpol from an icon in the menu bar and one window, never a terminal. The code is in [thinkpol-tray](https://github.com/KucherenkoIvan/thinkpol-tray), which has the first experiment.

## Decisions
- [The desktop app](../../docs/design/desktop-client.md#the-desktop-app) (owner, 2026-12-27). Native, in Rust, no web view, and lighter than the service under it (owner, 2026-12-24).
- It is built against a stand-in of the local API, whose calls are fixed: TP-371 to TP-373 build their other side at the same time.
- While the kill switch is off, the icon is orange, and the app notifies when it goes off and then once a day (owner, 2026-11-12).
- The app registers `thinkpol://`, and a click on a link opens the join window with the six digits and until when the link works.
- It needs no root for anything, and tells a service that is stopped from one it may not use and from one that isn't installed.

## Won't handle
- Several spaces, and the label for an entry another space owns: thinkpol has one space at a time.
- Split tunnel by site or by app: shown, not usable.
- Windows and Linux: tickets of their own after this one.
- A signed download, updates and opening with the system: with the releases (TP-360, TP-051).

## Done when
On a Mac with the service: every scene of the design can be reached by hand and looks right in light and dark; quitting ends the service and opening the app starts it; a click on a link ends connected after the admin approved.

## Notes
- 2026-10-29 from the TP-094 reviews (local-API access by group membership): back off after a `permission_denied`; on the first run right after the user was added to the group, wait about 10 s before reporting a refusal; tell `service_down` apart from `not_running`.
- Owner, 2026-11-12 (TP-204 dropped): no captive-portal pause.
- 2026-12-27: takes in TP-050 (a click on a link joins the space).

## Log
- 2026-10-10 created in backlog
- 2026-11-07 TP-139 verdicts noted
- 2026-12-27 docs: rewritten from the owner's design; the service's side is TP-371 to TP-373
- 2026-12-27 built in thinkpol-tray and reviewed, tried only against a stand-in of the service; in review until it was tried on a Mac with the real one
