---
id: TP-438
title: "The lab starts no test network while memory is short"
milestone: M5
area: lab
stream: verification
repo: thinkpol-vpn
size: S
depends_on: [TP-422]
refs: []
owner: ""
branch: ""
---

## Goal
A full lab doesn't fail because the machine it runs on is swapping.

## Notes
- `turn` in `lab/turn.go` starts the next lab when CPU is idle, or after 4 s, with 34 up at most, since "they fit in some 8 GB". The machine had 6.6 GB available on 2026-12-29, as others use it too.
- A full lab that night wrote up to 6,000 pages a second to swap and waited for the disk for 13 % of a minute. In that half minute three tests lost their links: `TestConnectionsSwitchOnABadNetwork`, `TestNodesMeetWithoutTheirServers` and `TestLinksStayUpAtProductionTimings/reality`. Alone they passed three times out of three, on the branch and on master. A green lab swaps too, at less than 5,000 pages, with 1.5 %.

## Decisions
- The next lab waits while the machine has less memory available than a lab needs, whatever the CPU says, for as long as others are up that will give theirs back. With none up it starts.
- Measured by what the kernel calls available, not by a number of labs for this one machine. 34 stays the most.

## Done when
- Two full labs in a row pass on the machine as it is, swap out no more than a few hundred pages a second in any minute, and take no more than a minute longer than before.

## Log
- 2026-12-29 created in backlog, from TP-436's full labs
