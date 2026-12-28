---
id: TP-417
title: "A member can leave a space"
milestone: M5
area: agent
stream: clients
repo: thinkpol-vpn
size: M
depends_on: []
refs: [S1, docs/design/configuration.md#four-places]
owner: agent-leave
branch: tp-417-leave
---

## Goal
A member can take their machine out of a space by themself: in the app, on the phone, or with `tpol leave`. Today only wiping files as root does it.

## Decisions
- Asked for by the owner, 2026-12-28.
- Leaving turns the kill switch off, disconnects, and removes what made the machine a node: its keys, the space's keys, the map, the lists, how others were last reached, and the member's choices, which name this space's exits and nodes. Then the service runs on as on a machine that is in no space yet, and the next join link works without a restart by hand.
- It works while disconnected, while no server answers, and after the admin has removed the machine.
- A crash halfway ends as still in the space or as out of it, never in between.
- The app asks once before it leaves, and says that the kill switch goes off and that coming back takes a new join link. `tpol leave` asks too, or takes `-yes`.
- Whoever may join on this machine may leave.
- The admin isn't told: the machine stays in the admin app until it is removed there.

## Won't handle
- A node that runs closed off: it has no member. It is refused.
- Wiping the disk's free space of the old keys.

## Done when
In the lab a machine that joined by a link leaves with the kill switch on: the internet works, no key, map or list is left on it, and it joins a second space by a link right after. The Mac app and the phone app have it too.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-leave, branch: tp-417-leave
