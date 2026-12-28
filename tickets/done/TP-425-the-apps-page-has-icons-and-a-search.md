---
id: TP-425
title: "The phone's page of apps has their icons and a search"
milestone: M5
area: the Android app
stream: clients
repo: thinkpol-vpn
size: S
depends_on: [TP-420]
refs: [R10]
owner: agent-clients
branch: tp-425-app-icons
---

## Goal
On the page *Apps* a member finds an app at a glance or by typing, among the hundred or more that a phone has.

## Decisions
- Owner, 2026-12-28: each app with its icon, and a search on the page.
- Everything is in the app's window (repository thinkpol-android). Nothing of the agent's changes.
- The search looks at an app's name and its package name, whatever the case. What was picked stays picked while the page shows only some of the apps, and leaving the page sends all of it, as before.

## Won't handle
- Icons of apps on the list that aren't on the phone: the row has none.
- The admin app: it has no phone to ask for names or icons.
- An icon that changes while the window is open: the old one stays until the window is opened again.

## Done when
In the emulator with a hundred apps or more: the page opens without a wait that one notices, scrolls smoothly, shows each app's own icon, and typing part of a name leaves the apps that match. An app picked from a search uses the tunnel once the page is left.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-clients, branch: tp-425-app-icons
- 2026-12-28 in-progress → review — thinkpol-android, branch tp-425-app-icons. Seen in the emulator with 120 apps and a stand-in for the agent; the real agent took a list picked from a search, but with no server to connect to, so the app's traffic in the tunnel wasn't seen.
- 2026-12-28 review → done. Merged as reviewed, in thinkpol-android.
