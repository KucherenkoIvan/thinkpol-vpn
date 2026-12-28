---
id: TP-429
title: "The desktop app lists the spaces and switches between them"
milestone: M5
area: thinkpol-tray
stream: clients
repo: thinkpol-vpn
size: M
depends_on: [TP-426, TP-427]
refs: [D9, docs/design/desktop-client.md#the-desktop-app]
owner: "agent-tray"
branch: "tp-429-spaces"
---

## Goal
A member sees their spaces and switches with one click, on the Mac and on Windows. The phone is TP-432.

## Decisions
Owner, 2026-12-28.
- The spaces are at the top of the tray's menu, the active one ticked. In the window a click on the space's name opens the list.
- Each has its mode beside its name: in LAN the kill switch doesn't apply.
- A join link opened in a space opens the join window, as it does without one. Join leaves the space at once and waits for the admin; the spaces it is in stay in the list, and a click on one gives the joining up.
- Leave asks for the space it is about, by name.

## Won't handle
- What goes on in a space that isn't active: nothing is known of it.
- A switch that the CLI makes while the app is open: the app says "Not running" for the second that the service is away, as after any end that it didn't ask for.
- On Windows, a window opened in the middle of a switch doesn't know of it, and says "Starting…" for that second.
- A Leave of another space that the CLI has made the active one within the last second: the question doesn't say yet that the kill switch goes off with it.

## Done when
On both systems a machine in two spaces goes from the one to the other and back, and joins a third by a link meanwhile.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 the phone is a ticket of its own, TP-432: the two apps share no code
- 2026-12-28 backlog → in-progress — owner: agent-tray, branch: tp-429-spaces, in thinkpol-tray too, there from TP-427's branch
- 2026-12-28 in-progress → review — built in thinkpol-tray, reviewed, the findings answered
- 2026-12-28 review → done — merged into thinkpol-tray master; the switch ran against the real service in the lab. Not seen by anyone yet: the window on Windows, dark menus there
