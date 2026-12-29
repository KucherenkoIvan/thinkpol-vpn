---
id: TP-438
title: "A full lab fails when the machine under it stalls"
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
A full lab that is red because its machine stood still can be told from one that is red for the code.

## Notes
- Seen on 2026-12-29 in the second full lab of TP-436. `TestConnectionsSwitchOnABadNetwork`, `TestNodesMeetWithoutTheirServers` and `TestLinksStayUpAtProductionTimings/reality` lost their links within the same 27 seconds, each in a network of its own.
- It wasn't the code: alone, the three passed three times out of three on the branch and on master, with the same timings, and the next full lab passed on the same commit.
- **The cause isn't known.** In that minute the CPUs waited for the disk for 13.4 % of the time, against 0.9 % in the worst minute of the green lab after it. Memory doesn't explain it: both had about 2 GB available at the lowest, and the green one swapped out more (7,750 pages a second against 6,000). So holding tests back while memory is short, the first idea here, would have changed nothing.
- `turn` in `lab/turn.go` starts the next lab when CPU is idle, or after 4 s, with 34 up at most.

## Won't handle
- Nothing is built on one case. When it happens again, note which minute it was and what `sar -u`, `-d` and `-W` say of it, and look for what they have in common.

## Log
- 2026-12-29 created in backlog, from TP-436's full labs
- 2026-12-29 rewritten: the numbers of the next lab don't bear out that memory was the cause
