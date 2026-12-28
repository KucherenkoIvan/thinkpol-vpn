---
id: TP-416
title: "The canvas shows what is wrong with any machine"
milestone: M4
area: admin app
stream: administration
repo: thinkpol-admin
size: M
depends_on: [TP-041]
refs: [A8]
owner: claude
branch: tp-416-canvas
---

## Goal
A broken link between two servers, or a server nobody hears from, shows on the canvas, wherever the admin is.

## Decisions
- Owner, 2026-12-24: on the canvas only what is wrong, no bars and no numbers; everything else in a machine's Health tab.
- Owner, 2026-12-28: wrong is a broken link between two servers, a server nobody hears from, and a problem a server reports. A phone or a laptop that is offline isn't; it shows in its Health tab.
- The Health tab of any machine lists its links: transport, delay, speed, since when up or down, why it failed last; below them what the machine reports, and what happened in the last minutes.
- "Nobody hears from it" is told apart from "this app can't reach it" by the other servers' reports.

## Won't handle
- A button that reads a machine's log: later.
- The admin's computer may get a smaller MTU, as it is a peer of every server now and the longest path sets it.

## Done when
In the app on the lab's space, a cut link between two servers turns wrong on the canvas and right again after it heals, and a machine's Health tab shows its links from the other machines' reports.

## Log
- 2026-12-28 created in backlog, at the owner's yes to the design
- 2026-12-28 backlog → in-progress — owner: claude, branch: tp-416-canvas (here and in thinkpol-admin)
