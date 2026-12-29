---
id: TP-444
title: "The lab's container tests pass on a Mac"
milestone: M5
area: lab
stream: verification
repo: thinkpol-vpn
size: S
depends_on: []
refs: []
owner: "agent-tp-444"
branch: "tp-444-container-tests-on-a-mac"
---

## Goal
A full lab on a Mac is green when the code is, so that it can be used beside the Linux machine.

## Notes
- Full lab on a Mac with Docker Desktop 4.103 on 2026-12-29: 4m28s, all green but `TestContainerRelay`, `TestContainerExit` and `TestContainerTransportPlugin`. With the Docker before it 26 tests failed.
- All three stop at "the container's bounding set is 00000000000010e0, want 0000000000000000". They run on the host, not in a node, and `capBits` in `lab/capbits_other_test.go` gives 0 on any system but Linux.

## Done when
The three pass on a Mac and on Linux, and a full lab on a Mac is green.

## Log
- 2026-12-29 created in backlog, from the first full lab on a Mac
- 2026-12-29 backlog → in-progress — owner: agent-tp-444, branch: tp-444-container-tests-on-a-mac
- 2026-12-29 in-progress → review — the three pass on a Mac (Docker Desktop 4.103) and on Linux; a wrong capability number fails them on a Mac. Two reviews, no defect found. Not run here: the full lab on a Mac
