---
id: TP-446
title: "Two homes always find each other at the public relays"
milestone: M5
area: p2p
stream: verification
repo: thinkpol-vpn
size: M
depends_on: [TP-396, TP-419]
refs: []
owner: agent-tp-446
branch: tp-446-homes-meet
---

## Goal
Two members at home, in a space without a server, reach each other within a minute, every time.

## Notes
- In the first full lab on a Mac, 2026-12-29, `TestAMachineJoinsAtAHomeComputer/the_admin's_own` failed before anyone joined: device-a didn't reach device-c in 4 minutes. Usually it takes about 16 s, and it had never failed in the kept labs of the Linux machine.
- The lab's meeting place heard one address only, about eight times in those 4 minutes. So one of the two never asked, or its packets never got there.
- The second full lab on that Mac passed it.

## Done when
It is known which of the two was silent and why. If thinkpol was wrong, a test forces it and the fix is in; if the lab was, the lab is put right.

## Log
- 2026-12-29 created in backlog, from the first full lab on a Mac
- 2026-12-29 backlog → in-progress — owner: agent-tp-446, branch: tp-446-homes-meet
