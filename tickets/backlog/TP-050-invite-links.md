---
id: TP-050
title: "A click on a link joins the space"
milestone: M5
area: cmd/thinkpol-tray
stream: clients
repo: thinkpol-vpn
size: M
depends_on: [TP-362, TP-049]
refs: [D7]
owner: ""
branch: ""
---

## Goal
Opening a link hands it to the thinkpol installed on that machine, which joins (owner, 2026-12-24).

## Decisions
- The tray app registers `thinkpol://` on each system. macOS allows that only to an app, which is why it isn't part of the command line's ticket (TP-362).
- The app makes the same call as `tpol join`, and shows the two switches (overlay, tunnel), the name and the six digits.

## Won't handle
- A machine without thinkpol: nothing opens the link there.

## Done when
On a machine with the app installed, a click on a link ends connected after the admin approved.

## Log
- 2026-10-10 created in backlog
- 2026-10-15 docs (backlog grooming): Notes on invite connected vs pending (UX design round)
- 2026-12-24 docs: rewritten: opening a link hands it to the installed thinkpol
