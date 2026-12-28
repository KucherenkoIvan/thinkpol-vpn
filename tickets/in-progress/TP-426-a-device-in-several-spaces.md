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
- **A join link opened in a space:** the machine stays connected while the admin decides. Then the new space is in the list, and the member switches when they like. A kill switch that is on lets the join request out, and nothing else.
- **The machine's own choices:** kill switch, allow local network, connect on boot. **Each space's:** mode, exit, split tunnel, transports, address rules, a phone's apps.
- **The kill switch stays on over a switch.** A machine that was connected connects in the other space, one that wasn't doesn't. There is no way back by itself when the other space doesn't answer.
- **Leaving is for one space,** the active one or another. After the active one the machine is in none, disconnected, and the others stay in the list.
- **A computer that is in a space can begin another.** It switches there at once, as its admin sits at it.
- A machine that is in a space today stays in it, with its choices.

## Won't handle
- Two spaces at once, a switch by network or place, a space per app.
- Servers in several spaces (N5): a node that runs closed off refuses all of this.
- A space that isn't active hears nothing: a newer map comes, and a removal shows, after the switch.
- An approved space that nobody switched to for 7 days: it needs a new join link.
- A map handed in for a space that isn't active is refused, with a code of its own.
- A crash in the middle of a switch may leave the machine in none of its spaces, disconnected. All are still in the list, and a kill switch that was on holds.

## Done when
In the lab, a machine that downloads something through its first space opens a link to a second one, which has no server; the download goes on until after Approve. One command switches: the second space's machines answer, the first one's don't. With the kill switch on nothing but thinkpol's own packets leaves at any moment of it. It switches back without a link, and leaves either of the two. Killed at any moment, it starts again with both in the list.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-tp-426, branch: tp-426-spaces
