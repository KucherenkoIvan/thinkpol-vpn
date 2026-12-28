---
id: TP-433
title: "Refresh asks every link now"
milestone: M5
area: agent, desktop app, phone app
stream: clients
repo: thinkpol-vpn
size: S
depends_on: [TP-429, TP-432]
refs: [docs/design/path-liveness.md#idle-and-double-failure, docs/design/desktop-client.md#the-desktop-app]
owner: agent-tp-433
branch: tp-433-refresh
---

## Goal
Whoever looks at the window can ask how things are this second. The window is redrawn every second, but what it shows can be old: a quiet link is measured every 5 to 24 s, one busy both ways or at rest not at all, and a link that failed waits a minute or more for its next try.

## Decisions
- Owner, 2026-12-28: a swipe in the phone app, Cmd+R or F5 in the desktop app, to refresh and check the current status.
- It does something, not only redraw: every open link sends a probe now, every link that failed is dialed now, and one at rest is woken; it rests again by its usual rule.
- One new call of the local API, for whoever may connect and disconnect. Repeated while one is under way, it changes nothing: it can't be used to flood a neighbor.
- On the phone the usual pull down at the top of the list, with the system's own spinner; on the desktop Cmd+R on the Mac, F5 and Ctrl+R on Windows. The sign goes away once every link has answered or failed, after 10 s at the latest.
- The admin page isn't part of it: a reload of the page asks already.

## Won't handle
- Refreshing by itself while the window is open: more traffic, and a steady beat is what links avoid (path-liveness.md).
- A device that waits for its approval doesn't ask for it sooner: it is in no space yet, so there is nothing to refresh.
- A direct link to another device whose ways all failed lately isn't tried before their wait is over (1 to 30 min): the wait keeps the other device from being asked too often. The refresh ends at once and the link stays down.
- A reply that was already on its way when the refresh came stands for the refresh's own: the delay it gives is a round trip old at most.
- A refresh in the very moment a link goes to rest may show its sign up to 10 s, though the link is woken by the next one.

## Done when
In the lab, a refresh gives a new delay for a link busy both ways and for one at rest within 2 s, and a link whose far end came back is up without its wait. Twenty refreshes in a second send one probe over each open link (a neighbor may have two for a moment, while one takes over from the other).

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-tp-433, branch: tp-433-refresh, on top of TP-432, which is in review
- 2026-12-28 in-progress → review. The lab: new delays 0.25 s after a refresh over a link with 200 ms more, a server that came back is up in 0.26 s with a redial interval of 10 min, twenty refreshes send one probe over each link; the test fails without the probe, without the hurry and without the shared answer. The phone app pulled on an emulator: connected, disconnected, with a server that doesn't answer, on a short page. One review by two families, answered; it found that a direct link was dialed before the server's link it asks through. Not tried: the Windows window on a PC, a real phone.
- 2026-12-28 review → done, with the branches of the same name in thinkpol-tray and thinkpol-android; the full lab passed on the merged code
