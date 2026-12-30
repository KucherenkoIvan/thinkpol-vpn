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
- The tile is added in Android's own menu; the app has no button for it (after trying it).

## Notes
- Code: thinkpol-android, branch `tp-439-notification-tile`. The agent didn't change.
- Always-on VPN (seen on an Android 16 emulator): a disconnect by the tile holds, Android didn't start the VPN again in the 18 s that were watched. After a restart of the phone Android starts the app, and the agent connects only if "Connect at start" is on. Android then shows a notification of its own, "Disconnected from always-on VPN".
- After an update of the app or a start of the phone that doesn't connect, there is no notification.
- With the screen off nothing asks the agent for its state. No process stays for the tile or for the notification of a disconnect: the core ends 10 s after it.

## Won't handle
- The holder and the core killed at once: the VPN is gone until Android starts one of them again, as before. The menu, opened in that time, shows the tile's last state for up to 5 s, then the true one.
- Android's permission taken away after a disconnect: the notification still offers Connect. The tap changes it to "VPN not allowed", and its button then opens the app. The tile opens the app at once.
- On a locked phone the notification is there only if Android is set to show silent ones.
- Android itself removes the notification of a disconnect after three days.
- Two spaces of one name look the same in both.
- Between a tap on the notification's Connect and the first word of the agent, about half a second, it still says "Not connected". A second tap in that time only asks again.
- A Connect from the notification that Android or the agent refuses leaves it at "Not connected"; the tile opens the app then.
- A tap in the first moment after the menu opens, with no process of the app there, acts on the state the tile has by then, which may differ from the one Android still showed.
- A tap while the core is ending, 10 s after a disconnect, may be lost. A second one connects.
- After a new choice of transports for a server the notification and the tile may say "No server answers" for some seconds in which the window still says "Connecting…".

## Done when
On a phone in a space with the window closed, the notification and the tile each connect and disconnect, and each shows what the other or the window has done.

## Log
- 2026-12-29 created in backlog
- 2026-12-29 backlog → in-progress — owner: agent-tp-439, branch: tp-439-notification-tile
- 2026-12-29 in-progress → review — thinkpol-android 1792cbe, on its branch of the same name; two reviewers, their findings fixed or under "Won't handle"; checked on an emulator with Android 16, not on a phone. No change to the agent, no lab run
- 2026-12-29 merged: thinkpol-android 1d96b53; stays in review until the owner's phone has it
- 2026-12-29 the owner tried it on the phone: the button that offered the tile is out again, thinkpol-android 9755f52
- 2026-12-30 review → done: the owner has used Connect and Disconnect from the notification and from the tile on their phone, and both work
