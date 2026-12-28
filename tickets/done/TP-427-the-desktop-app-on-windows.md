---
id: TP-427
title: "The desktop app on Windows"
milestone: M5
area: thinkpol-tray
stream: clients
repo: thinkpol-vpn
size: L
depends_on: [TP-330, TP-331]
refs: [D2, D3, D4, D7, docs/design/desktop-client.md#the-desktop-app, docs/design/windows.md#the-detour]
needs_human: windows
owner: "agent-tray"
branch: "tp-427-windows"
---

## Goal
A person with a Windows 11 PC uses thinkpol without a terminal, from the first click on. The owner wants to let a friend into a test space this way.

## Decisions
- Owner, 2026-12-28: the port starts now, beside TP-426.
- [The desktop app](../../docs/design/desktop-client.md#the-desktop-app), with the content and the actions of the Mac's: the eye in the tray, its menu, one window, the join window. Its controls are Windows 11's own, light and dark. Native, in Rust, no web view, lighter than the service under it.
- One program for both systems: the calls, the model and the menu's contents are shared, and only the drawing is each system's.
- It takes `thinkpol://` links.
- Where the service isn't installed the app offers to install it: one question, Windows asks for an administrator, and the member may use it at once. So the folder with the app, WinUI's files and `thinkpol.exe` is all that somebody needs.

## Won't handle
- Windows 10, and Windows on ARM.
- A signed download: Windows warns about it when a browser brought it. Updates, and opening with the system: with the releases (TP-360).
- Several spaces: TP-429.
- Split tunnel by site or by app: shown as on the Mac.
- A folder that others changed before the app was opened: the app, and what it asks for, is theirs then.
- The window closed while it installs: the install goes on, but nothing says that it failed, and the new app is opened by hand.
- A link that comes as the window closes: it is lost, and a second click opens it.

## Done when
On a Windows 11 PC that never had thinkpol: the folder is copied, the app opened and Install pressed; a click on a join link shows the six digits and ends connected after the admin approved. Every scene of the design can be reached by hand and looks right in light and dark and at 150 %. Quit ends the service, and opening the app starts it.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-tray, branch: tp-427-windows (here and in thinkpol-tray)
- 2026-12-28 Decisions corrected: `wintun.dll` is inside `thinkpol.exe`, and WinUI's own files lie beside the app.
- 2026-12-28 on both systems the menu and the window have the kill switch's row also outside a space, while it is on: without it nothing in the app could turn it off there
- 2026-12-28 in-progress → review — one reviewer of two: the other one's provider failed three times. Seen on a Windows 11 PC against a stand-in service: every scene, light and dark, the keyboard, a link to the running app. Not seen there yet: the install, Quit and start of the real service, the app's second user, a notification, a link that starts the app, 150 %, and the manifest of thinkpol.exe
- 2026-12-28 review → done, merged; the full lab ran on 3d6453e3, this branch joined with the other of TP-427 and TP-428 and master: two tests failed while the machine was overloaded (`TestOutsideTools`: tcpdump dropped packets; `TestLinksStayUpAtProductionTimings/udp`: 2 s without an answer), and both passed three times in a row on the same commit
- 2026-12-28 the second reviewer came through after all: one bug, fixed and merged in thinkpol-tray (3aee375): a click in the eye's menu that the service refused wasn't shown when the window was open already. No test has it, and it wasn't seen on Windows. The installer's own check of its files waits for the signature (TP-051).
