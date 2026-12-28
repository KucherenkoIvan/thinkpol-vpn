---
id: TP-419
title: "A join link works in a space without a server"
milestone: M4
area: control-plane, agent
stream: administration
repo: thinkpol-vpn
size: M
depends_on: [TP-359, TP-417, TP-414]
refs: [A2, docs/design/control-plane.md#a-device-joins-by-a-link, docs/design/overlay.md#when-the-spaces-servers-cant-be-reached]
owner: "claude"
branch: "tp-419-join-file"
---

## Goal
A machine joins a space of home computers by a join link, exactly as it joins one with a server.

## Decisions
- Owner, 2026-12-28: a join link and nothing else, no file. The link only delivers what it takes to ask; who is let in is decided by the join code, as today. All that makes a machine a node comes after Approve.
- The link leads to one node with ingress on, a member's computer too, also the one the admin app runs on. It holds how to find that node by `p2p` (its key, STUN servers, Nostr relays) where a link to a server holds an address.
- The invite, the join request, the join code, Approve and Decline stay as they are.
- **A link that was used is worth nothing:** its secret ends once the approved machine has come in by its own. That goes for servers as well, where it works for 7 more days today and lets its holder cut the machine off (RR101).

## Won't handle
- A space with STUN or Nostr off and no server: the admin app makes no link there and says which is missing.
- Two networks that no `p2p` way opens between.
- Telling somebody who opens the link after that why nobody answers.

## Done when
In the lab, two home computers behind different routers and no server get a third one by a link. A copy opened before Approve hears that the link was used; one opened after the machine is in gets no answer and doesn't disturb it, at a server too.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → later, on hold until TP-421
- 2026-12-28 later → backlog: the owner decided for the one-time map and the join code, without waiting for TP-421
- 2026-12-28 the file is out, the owner decided for the join link alone
- 2026-12-28 backlog → in-progress — owner: claude, branch: tp-419-join-file
