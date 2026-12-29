---
id: TP-439
title: "The phone connects and disconnects from the notification and the quick settings"
milestone: M5
area: thinkpol-android
stream: clients
repo: thinkpol-vpn
size: S
depends_on: [TP-435]
refs: [D9]
owner: agent-tp-439
branch: tp-439-notification-tile
---

## Goal
A member turns the VPN on and off without opening the app.

## Decisions
Owner, 2026-12-29: a way to connect and disconnect from the app's notification, and a tile in the menu that is pulled down from the top.
- Both show the state the agent reports, as the window does, and never one of their own.
- After a disconnect the notification stays, with Connect on it, until it is swiped away.
- Connect works on a locked phone, Disconnect asks to unlock it first.
- Where a tap can't connect (in no space, or Android hasn't allowed the VPN), it opens the app.
- The app offers to add the tile, by Android's own question.

## Done when
On a phone in a space with the window closed, the notification and the tile each connect and disconnect, and each shows what the other or the window has done.

## Log
- 2026-12-29 created in backlog
- 2026-12-29 backlog → in-progress — owner: agent-tp-439, branch: tp-439-notification-tile
