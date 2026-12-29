---
id: TP-443
title: "The desktop app on Linux"
milestone: M5
area: thinkpol-tray
stream: clients
repo: thinkpol-vpn
size: L
depends_on: [TP-427, TP-429, TP-435]
refs: [D1, D2, D3, docs/design/desktop-client.md#the-desktop-app]
owner: agent-clients
branch: tp-443-linux
---

## Goal
A member on Linux has the same app as on the Mac and on Windows: the eye in the panel, one window with everything they pick, joining by a link, switching between spaces.

## Decisions
- Owner, 2026-12-29: it is part of the MVP. With the system's own controls, as on the other two; Ubuntu's desktop first.
- What it does and says is the shared part's (`src/app.rs`, `model.rs`, `menu.rs`, `service.rs`), as it is. Only the window, the eye, notifications and installing are Linux's own.

## Settle first
Pictures of the real window, light and dark, for the owner, before the rest is built.

## Done when
On Ubuntu a member installs it without a terminal, joins a space by a link, picks a mode, an exit and a transport, switches spaces, and quits. The eye shows the states it shows on the other two. Where the desktop has no place for the eye, the window does everything alone.

## Won't handle
- The package isn't signed: Ubuntu calls it unknown (owner, 2026-12-29).
- PCs with ARM: the package is for amd64.
- A desktop with no place for the eye: the window does everything, and nothing asks for an extension.
- An app that runs while the package is removed says "Not running" until it is quit.
- An install that fails leaves the package half-configured and the old service running; `dpkg --configure -a` or the next install finishes it.
- A join link stands in the app's command line, as on the other two, where the user's own programs could read it anyway.

## Log
- 2026-12-29 created in backlog
- 2026-12-29 backlog → in-progress — owner: agent-clients, branch: tp-443-linux (here and in thinkpol-tray)
- 2026-12-29 the owner chose the mock-up's row height; built: the window, the eye, `thinkpol.deb`. Checked in containers with systemd on Ubuntu 24.04 and 26.04: install over a node set up by hand, update, a cut-off and a failed update, removal, "Allow this user", a join link with and without the app running
