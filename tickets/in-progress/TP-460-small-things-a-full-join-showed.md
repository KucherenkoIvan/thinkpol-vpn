---
id: TP-460
title: "Small things that a full join on Windows showed"
milestone: M5
area: clients
stream: clients
repo: thinkpol-vpn
size: S
depends_on: [TP-453, TP-455, TP-459]
refs: [docs/design/desktop-client.md#the-desktop-app]
owner: agent-tp-460
branch: tp-460-small-things
---

## Goal
A clean Windows 11 joined two spaces from the setup file on, one with a server and one of two computers alone. Everything went through, and these were wrong or misleading on the way.

In the desktop app (thinkpol-tray):
1. While a machine waits for approval, "Until" has no day on Windows: ", 7:07 PM". Windows refuses the "month and day" format (`GetDateFormatEx` with `DATE_MONTHDAY` answers 1004, in every language); the short date works.
2. The same page says "Reaching the server…" also where the space has none.
3. The setup's window goes behind another window when it updates thinkpol while the app's own window is the active one.
4. The README doesn't say that the build needs Rust 1.101 (`trim-paths`): 1.100 stops with an error about a feature.

In the admin app (thinkpol-admin):
5. The header says "1 online" in a space of two computers that are connected to each other: only a node whose map is known counts, and a device that lets nobody in never says which map it has.
6. Right after the first Publish of a new space the header says "EOF", then "Not sent" with a button to send, for about two seconds, though everything goes well: thinkpol on this computer changes to the new space and its API is away for that time.
7. A line that is dropped between two cards makes no link and says nothing for 10 seconds when thinkpol on this computer isn't in the space. Then it says that thinkpol runs another space, also where it is in none.
8. The thinkpol that the admin app puts on servers says "dev" as its version: the Makefile asks for the version from inside the module's own folder, where Go has none to tell.

## Won't handle
- The canvas and its menus: they get a walk-through of their own.

## Done when
Each of the eight is right, the first on a real Windows. The admin app's own build puts a thinkpol on a server that says the version `go.mod` names.

## Log
- 2026-12-30 created in backlog, from two rehearsals of a friend's join
- 2026-12-30 backlog → in-progress — owner: agent-tp-460, branch: tp-460-small-things (also in thinkpol-tray, thinkpol-admin and thinkpol-android)
