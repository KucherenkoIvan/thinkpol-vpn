---
id: TP-455
title: "On Windows thinkpol is one setup file that says how it went"
milestone: M5
area: desktop/windows
stream: clients
repo: thinkpol-tray
size: M
depends_on: [TP-452]
refs: [docs/design/desktop-client.md#the-desktop-app]
needs_human: windows
owner: ""
branch: ""
---

## Goal
Somebody gets one file, opens it, answers Windows' question and has thinkpol, or reads why not. It goes away the way every program does, in Windows' settings.

## What happened
A zip with 210 files went over a messenger. On the other PC "Install" ended with no question from Windows and nothing that said whether it had worked. The app hides Windows' own message (`SEE_MASK_FLAG_NO_UI`) and shows one line for every failure. Removing it took a terminal.

## Settle first
See it fail on a clean Windows 11 with a file that a browser or a messenger brought (it has the mark of the web), as an administrator and as an ordinary user, with Windows' question on and off. Say what the cause was, or that it didn't show.

## Decisions
- One file for x64. Not signed for the MVP (owner, 2026-12-29), so Windows' warning stays.
- It ends with the app open, or with what went wrong in Windows' own words.
- An entry under "Installed apps" removes the service, the app and the firewall's rules, and asks once whether the spaces and keys go too.
- The same file updates an older version.

## Won't handle
- Windows 10, Windows on ARM, updates that come by themselves.

## Done when
On a clean Windows 11, with a file from a browser: installed, a join link opens the app, updated by a second file, removed from the settings, and nothing of it is left. With Windows' question refused it says so.

## Log
- 2026-12-29 created in backlog, from the first test with another person: two Windows PCs in two homes, a space without a server
