---
id: TP-432
title: "The phone app lists the spaces and switches between them"
milestone: M5
area: thinkpol-android
stream: clients
repo: thinkpol-vpn
size: S
depends_on: [TP-426]
refs: [D9, docs/design/desktop-client.md#the-desktop-app]
owner: agent-spaces-phone
branch: tp-432-spaces
---

## Goal
A member sees their spaces on the phone and switches with one tap.

## Decisions
Owner, 2026-12-28; the same as for the desktop app (TP-429).
- A tap on the space's name opens the list, the active one marked. Each has its mode beside its name: in LAN the kill switch doesn't apply.
- A join link opened in a space opens the join page, as it does without one. Join leaves the space at once and waits for the admin; the spaces the phone is in stay in the list, and a tap on one gives the joining up.
- Leave asks for the space it is about, by name.

## Won't handle
- What goes on in a space that isn't active: nothing is known of it.
- The moment in which Android puts one VPN in place of another (RR109): "Block connections without VPN" covers it. Before, a switch had no VPN for about 0.7 s.
- A join link that a tap on a space gave up is spent, as with Stop joining: joining takes a new one.
- After a Leave the next space opens not connected, as on every machine.
- A field for a join link while in a space: the link is opened, from a message or a scanned code.
- A space whose files go bad after the switch has read them: the holder starts the core again and again, and says so in the notification.
- A space that can't start what carries the traffic: the VPN goes, the window says "Can't connect", and traffic goes direct (RR109), as at any start.
- The VPN from Join until the admin has approved: there is none (RR109), as the phone has no kill switch of its own. A tap on a space ends the joining and connects.

## Done when
A phone in two spaces goes from the one to the other and back, and joins a third by a link meanwhile. Nothing leaves around the VPN while it switches.

## Log
- 2026-12-28 created in backlog, split from TP-429
- 2026-12-28 backlog → in-progress — owner: agent-spaces-phone, branch: tp-432-spaces
- 2026-12-28 in-progress → review. On an emulator in two spaces: there and back in the window, a third joined by a link meanwhile, each space's own apps, the last active one after a restart. A switch leaves 50–205 ms around the VPN where it was some 700, as any new VPN there does. One review by two families, answered; it found a VPN left up over a space that has the phone serve
- 2026-12-28 review → done — merged here and in thinkpol-android; full lab green on the join with TP-413. Not on a real phone yet
