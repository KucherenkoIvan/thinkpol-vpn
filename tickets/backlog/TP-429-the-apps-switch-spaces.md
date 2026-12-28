---
id: TP-429
title: "The apps list the spaces and switch between them"
milestone: M5
area: thinkpol-tray, thinkpol-android
stream: clients
repo: thinkpol-vpn
size: M
depends_on: [TP-426, TP-427]
refs: [D9, docs/design/desktop-client.md#the-desktop-app]
owner: ""
branch: ""
---

## Goal
A member sees their spaces and switches with one click, on the Mac, on Windows and on the phone.

## Decisions
Owner, 2026-12-28.
- The spaces are at the top of the tray's menu, the active one ticked. On the phone, and in the window, a tap on the space's name opens the list.
- Each has its mode beside its name: in LAN the kill switch doesn't apply.
- A join link opened in a space opens the join window, as it does without one. Join leaves the space at once and waits for the admin; the spaces it is in stay in the list, and a click on one gives the joining up.
- Leave asks for the space it is about, by name.

## Won't handle
- What goes on in a space that isn't active: nothing is known of it.

## Done when
On each of the three a machine in two spaces goes from the one to the other and back, and joins a third by a link meanwhile.

## Log
- 2026-12-28 created in backlog
