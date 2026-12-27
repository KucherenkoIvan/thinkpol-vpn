---
id: TP-376
title: "Another user of the Mac allows themselves in the app"
milestone: M5
area: thinkpol-tray
stream: clients
repo: thinkpol-vpn
size: S
depends_on: []
refs: [docs/design/desktop-client.md#the-desktop-app]
owner: agent-allow-user
branch: tp-376-allow-this-user
---

## Goal
Only the user who installed thinkpol is in the group that may use it. For any other user of the Mac the app says "Not in the thinkpol group" and offers nothing. It gets a button, "Allow this user", after which the app works.

## Decisions
- The button is there only in that state, in the window and as an item of the menu (owner, 2026-12-27: "yes").
- macOS itself asks for an administrator's name and password. The app never sees them and gets no lasting right.
- It adds the user who runs the app, nobody else, to the group and changes nothing more.

## Won't handle
- Taking a user out again: an administrator does it in the system's own way.
- Windows and Linux: with their apps.

## Done when
A user outside the group clicks the button, an administrator's password is given, and within seconds the app shows the service, without logging out. Cancelling changes nothing, and a failure is said in a few words.

## Log
- 2026-12-27 created in in-progress, owner: agent-allow-user, branch: tp-376-allow-this-user (in thinkpol-tray)
- 2026-12-27 in-progress → review, merged to thinkpol-tray's `master`: lint and tests pass, both reviews answered. Not checked: the system's question itself and a second user, the owner's device step
- 2026-12-27 review → done: tried by the owner with a second user of the Mac, works
