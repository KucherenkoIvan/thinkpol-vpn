---
id: TP-426
title: "A device is in several spaces, one at a time"
milestone: M5
area: agent
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-417, TP-419]
refs: [D9, docs/design/desktop-client.md#desktop-client, docs/design/configuration.md#four-places]
owner: agent-tp-426
branch: tp-426-spaces
---

## Goal
A member's machine is in their own space and in their family's, and they pick the one it runs. Today a second join link is refused until the machine has left the first space.

## Decisions
All of the owner, 2026-12-28.
- **One space at a time.** A switch stops everything of the one and starts from the files of the other. Traffic needn't survive it, and nothing runs, asks or watches for the spaces that aren't active.
- **A join link accepted in a space** takes the machine out of that space at once: it is in none while the admin decides, as a machine that joins its first one, then in the new space, connected. The old one stays in the list. Declined, or given up, the machine stays in none, and the member picks a space from the list. What can be refused is refused before anything stops.
- **The machine's own choices:** kill switch, allow local network, connect on boot. **Each space's:** mode, exit, split tunnel, transports, address rules, a phone's apps.
- **The kill switch stays on over a switch,** and while the machine waits for the admin, days if it has to: it lets out the join request and nothing else. The member can turn it off in no space too. In a space in mode `lan` it is kept and not applied, as today. A machine that was connected connects in the other space, one that wasn't doesn't. There is no way back by itself when the other space doesn't answer.
- **Leaving is for one space,** the active one or another. After the active one the machine is in none, disconnected, and the others stay in the list.
- **A computer that is in a space can begin another.** It switches there at once, as its admin sits at it.
- A machine that is in a space today stays in it, with its choices.

## Won't handle
- Two spaces at once, a switch by network or place, a space per app.
- Servers in several spaces (N5): a node that runs closed off refuses all of this.
- A space that isn't active hears nothing: a newer map comes, and a removal shows, after the switch.
- While the machine waits in no space, its kill switch's rules aren't renewed every 10 s: one that other software removed is back with the next try to join or the next start.
- A crash after a link was accepted and before the old space stopped: the machine is still in the old one, and the link is opened again.
- A map handed in for a space that isn't active is refused, with a code of its own.
- A crash in the middle of a switch may leave the machine in none of its spaces, disconnected. All are still in the list, and a kill switch that was on holds.

## Done when
In the lab, a machine that downloads something through its first space accepts a link to a second one, which has no server; the download ends there, and after Approve the second space's machines answer, the first one's don't. With the kill switch on nothing but thinkpol's own packets leaves at any moment of it. One command switches back without a link, and it leaves either of the two. Killed at any moment, it starts again with both in the list.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-tp-426, branch: tp-426-spaces
- 2026-12-28 the owner changed the decision on join links: a machine leaves its space as its member accepts the link, not once the admin approved
