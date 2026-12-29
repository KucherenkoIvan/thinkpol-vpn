---
id: TP-459
title: "The app opens at login, with Connect at start on"
milestone: M5
area: clients
stream: clients
repo: thinkpol-vpn
size: S
depends_on: [TP-455, TP-443]
refs: [docs/design/desktop-client.md#the-desktop-app]
owner: agent-tp-459
branch: tp-459-opens-at-login
---

## Goal
After a restart thinkpol connects by itself with "Connect at start" on, but nothing shows it: the desktop app stays closed until somebody opens it, on Windows, macOS and Linux alike. On Windows it hides more than that: on a slow disk the service can miss the time Windows gives it to start, Windows doesn't try again, and the PC is unprotected with nothing on the screen to say so (seen on a clean Windows 11 on a loaded disk, 2026-12-29). Opening the app starts a service that isn't running.

## Decisions
- With "Connect at start" on, the app opens at each user's login: only the eye, no window (owner, 2026-12-29). With it off it doesn't stay open. There is no switch of its own.
- The switch is the machine's, and the app reads it from the service; it keeps no copy.
- At login the app does what it does whenever it is opened, a stopped service included.
- What a member turned off in their system's own list of startup apps stays off, over updates too.

## Won't handle
- A user the service doesn't answer: at login the app ends without a word. "Allow this user" is for when they open it.
- A Linux desktop that shows no such icons: the app is there unseen, and opening it shows its window.
- On the Mac, the switch turned off elsewhere while the app is closed: the next login opens the app once more, and it ends unseen and takes itself out.
- On the Mac, an app that is deleted and then put back at the same place isn't among the login items again before the switch goes off and on: it can't be told from one that the member took out.
- On the Mac, a try to get among the login items that fails isn't repeated before the switch goes off and on: a refusal of the member's looks the same.
- The service itself trying again after it missed Windows' limit, on a PC where nobody signs in.

## Done when
On each of the three systems: with the switch on, signing in shows the eye and no window, once, also where the app is open already; with it off no app is left running. On Windows a service that didn't start at boot is started by it. Removing thinkpol leaves nothing that starts at login. `desktop-client.md` says it as it is.

## Log
- 2026-12-29 created in backlog, at the owner's yes
- 2026-12-29 backlog → in-progress — owner: agent-tp-459, branch: tp-459-opens-at-login (thinkpol-vpn and thinkpol-tray)
- 2026-12-29 in-progress → review — reviewed by go-paranoid and Grok, answered. Not verified: a real sign-in on Windows and on a Mac, and what macOS says when the app puts itself among the login items. The Linux package and the eye without a window were checked in containers, on arm64.
- 2026-12-29 checked on a clean Windows 11, in a space: after a restart and after a sign-in one eye and no window, connected; a second run at login beside the open app changes nothing; with the switch off nothing stays; a service that was stopped is started by the sign-in; a join link opened in the middle of a sign-in finds one app and its form; a user the service doesn't answer sees nothing; turned off in Windows' list of startup apps it stays off over an update; a removal leaves nothing that starts at login
- 2026-12-29 merged to `master` in both repos: lint, unit tests and the full lab pass. Stays in review until it was seen on a Mac
