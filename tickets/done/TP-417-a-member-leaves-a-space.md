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
- A crash right after the machine left, and then somebody who puts the files in `left/` back into `space/` by hand: the machine is a node again, reports `left/` as unexpected and keeps it until it leaves again.
- A file that can't be removed (a disk that is read-only): the service says so and doesn't start until it can.

## Done when
In the lab a machine that joined by a link leaves with the kill switch on: the internet works, no key, map or list is left on it, and it joins a second space by a link right after. The Mac app and the phone app have it too.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-leave, branch: tp-417-leave
- 2026-12-28 in-progress → review. The steps are Quit's, then one rename of `space/` to `left/`, which is the moment the machine is out, then a start in no space, which removes the rest. `config.json` and the plugins stay: nothing in them is the space's, and a second joining with other switches doesn't run into the first one's. A service started with `-map` or `-no-config` refuses (`files_elsewhere`). The service's log in memory, which only root reads, still has the old space's lines until it restarts. Docs that were wrong: internal/agent's doc.go and the words of `already_in_space` had leaving as done by hand; api-overview.md counted 23 calls. The Mac app is in thinkpol-tray, same branch name. The phone's core goes on in no space as `up` does (`mobile/core.go`); its window's row for it isn't part of this branch. Not checked: Windows (built and linted only), the real app against a real service.
- 2026-12-28 review → done. In the full lab on the merged tree the machine leaves with the kill switch on and joins a second space. The phone app's row for it comes with TP-420, whose window it is; its core has it here.
