---
id: TP-441
title: "The admin page looks like the desktop and phone apps"
milestone: M5
area: thinkpol-admin
stream: clients
repo: thinkpol-vpn
size: S
depends_on: [TP-416, TP-430, TP-435]
refs: [docs/design/desktop-client.md#the-desktop-app]
owner: agent-admin-look
branch: tp-441-native-look
---

## Goal
The admin page has the look of the desktop and phone apps, light and dark by the system's setting.

## Decisions
Owner, 2026-12-29, from pictures.
- The page keeps its places, words and behaviour; only the look changes.
- Blue is on or chosen, amber is changed here and not published, red is broken.

## Won't handle
- What the owner wants changed in the canvas and the menus: they go through the page with us first.
- An approval that is refused closes the open window all the same: the page can't wait for the answer, as the admin may have opened another by then.
- When a map goes out while the pointer rests on a line of the list, the machine of that line can stay chosen. Escape or a click on the canvas ends it.
- What can't be used stays fainter than other text, as in the apps.

## Done when
Every window and state of the page is in the new look, light and dark, with 28 machines and in a small browser window, and the page's tests pass time after time.

## Log
- 2026-12-29 created in backlog, at the owner's yes to the pictures
- 2026-12-29 backlog → in-progress — owner: agent-admin-look, branch: tp-441-native-look
- 2026-12-29 in-progress → review — both reviews answered. The test that failed now and then showed two faults of the page: the late answer to a publish closed windows opened since, and the end of a publish closed the panel with newer changes in it. Not verified: other browsers than Chrome, and a real space.
- 2026-12-29 review → done, merged: thinkpol-admin 53cd56a
