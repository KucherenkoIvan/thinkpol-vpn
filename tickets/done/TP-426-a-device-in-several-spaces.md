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
- While the machine waits in no space, its kill switch's rules aren't renewed every 10 s: one that other software removed, or that failed, is back with the next try to join or the next start. Without a link nothing tries, and an allowed local network isn't followed to another one either.
- A map handed in for a space that isn't active is refused, with a code of its own.
- If the old space's files can't be put aside for a join (a full disk), the machine goes on in the old space, the service's log says why, and the link is to be opened again. `thinkpol join`, which watched, may say "Joined." then.
- A crash while a space that isn't active is being left leaves it in the list as one that doesn't read. It is left once more.
- After the update to this version a device fetches its lists again, once: they are kept by space now.
- With the kill switch off nothing is held back while the machine is in no space. That goes for split tunnel `off` and `domestic-direct` too, whose rules after a crash are for a connection that is meant up, and here none is.
- In a space without a server a machine has no exit yet, so it joins in mode `lan`, where the kill switch isn't applied: other programs' traffic leaves while that space is the active one. It is held while the machine waits for the approval, and again after the switch back.
- A return to the version before this one (`service update -rollback`, or an update that failed its check) has the defaults for what is each space's now: mode, exit, split tunnel, transports, address rules, a phone's apps. The kill switch, the local network and connect on boot stay.
- If the disk fails in the middle of recording a switch, the switch may be reported as failed and come at the next start all the same.

## Done when
In the lab, a machine that downloads something through its first space accepts a link to a second one, which has no server; the download ends there, and after Approve the second space's machines answer, the first one's don't. With the kill switch on nothing but thinkpol's own packets leaves at any moment of it. One command switches back without a link, and it leaves either of the two. Killed at any moment, it starts again with both in the list.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-tp-426, branch: tp-426-spaces
- 2026-12-28 the owner changed the decision on join links: a machine leaves its space as its member accepts the link, not once the admin approved
- 2026-12-28 in-progress → review — "Done when" passes in the lab, twice: to a space with a server the kill switch holds over every step; to one of home computers alone the machine joins in mode `lan`, so there it holds but for the time in that space ("Won't handle"). A review found that a status read could stop the service of a machine in no space for good: fixed. Not verified: a real phone, macOS and Windows by hand
- 2026-12-28 review → done, merged; the full lab passed on 952a1181
