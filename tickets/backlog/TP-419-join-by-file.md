---
id: TP-419
title: "A machine joins a space without a server, by a file that works once"
milestone: M4
area: control-plane, agent
stream: administration
repo: thinkpol-vpn
size: L
depends_on: [TP-359, TP-417]
refs: [A2, docs/design/control-plane.md#a-device-joins-by-a-link, docs/design/overlay.md#when-the-spaces-servers-cant-be-reached]
owner: ""
branch: ""
---

## Goal
A machine joins a space of home computers, which has no server that a join link could name. The admin sends it a file, and from there it goes as with a join link.

## Decisions
- Owner, 2026-12-28: a one-time map in the file, and the six digits of the join code.
- The file is for one machine and holds one-time keys and a one-time map. They are good for handing in a join request to one node of the space and, once approved, for the first map from it. Nothing else of the space is in it, and with them nothing else can be reached, no program of that node either.
- The machine makes its own keys. The first join request is kept; the admin compares the join code and approves or declines, as with a link.
- The map with the machine's own keys ends the file's. Whoever opens the file later is told that it was used. An unused one ends after 7 days, as a link does.
- The node that is asked is any with ingress on, a member's computer too, found by `p2p` with STUN and Nostr. The request waits there until the admin app is open: only the app signs a map.
- `tpol join <file>` and the apps open it, with the member's choices as with a link.
- The glossary gets **join file** and **one-time map**.

## Won't handle
- A space with STUN or Nostr off and no server: the admin app offers no file there and says which is missing.
- Two networks that no `p2p` way opens between.
- A machine that is in a space already: refused, as with a link.

## Done when
In the lab, two home computers behind different routers and no server get a third one by a file. A copy opened afterwards is told that it was used and gets nothing, one opened at the same time shows another join code, and the one-time keys reach no program of any node. The Mac app and the phone app open the file.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → later, on hold until TP-421
- 2026-12-28 later → backlog: the owner decided for the one-time map and the join code, without waiting for TP-421
