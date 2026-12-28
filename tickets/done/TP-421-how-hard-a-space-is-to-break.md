---
id: TP-421
title: "How hard is it to break into a space"
milestone: M4
area: tests
stream: verification
repo: thinkpol-vpn
size: M
depends_on: [TP-359]
refs: [S1, A2, docs/design/control-plane.md#a-device-joins-by-a-link, docs/design/security.md#threat-model]
owner: ""
branch: ""
---

## Goal
The owner knows what each thing somebody could get hold of is worth to them, from trying it on a space in the lab, not from reading the design.

## Decisions
- Asked for by the owner, 2026-12-28.
- What the attacker has, one case each: only a server's address; a join link, before its machine used it, after, and past its end; the folder of a member's machine; everything on a server; the machine of a node that was removed; a member's node that wants more than its map gives it.
- That somebody reads a member's chat and uses a join link before the member does is taken as given and not tried (owner, 2026-12-28). What the join code then stops is part of the link's case.
- Per case: into the space or not, what they read, whom they reach, how long it lasts, what the admin and the member notice, and what ends it.
- Only in the lab, on a space made for it.

## Won't handle
- The admin's own computer in somebody's hands: whoever has the signing key is the admin. TP-036 is the answer to that.
- Flooding a server.

## Done when
One table with the cases, what was tried and what came of it. What gets further than docs/design/security.md or RESIDUAL-RISKS.md says is reported to the owner before it is written down in public.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → later — on hold (owner)
- 2026-12-28 later → done (closed, owner): a review of the design and the code found nothing beyond what security.md and RESIDUAL-RISKS.md say. The table and the lab tests of "Done when" are not kept
