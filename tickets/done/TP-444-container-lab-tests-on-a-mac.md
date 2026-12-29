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
- A second cause: `TestEgressInterface/supervisor` failed there too, with 0 of its 5 late packets dropped in `input`. It set only `all/rp_filter` to 1, and the larger of that and the interface's own value counts. Where `default` is 0, as in Docker on a Mac, that is strict, and the kernel drops the five before `input` (its `IPReversePathFilter` counts 5), for the interface's routes go with `Close`. Where `default` is 2, as on the Linux machine, it is loose: there the test never tried the strict filter it is about. Now traffic runs under a strict filter and the late packets under a loose one, everywhere.
- The same test's check that nothing answers those packets could not fail: it counted answers from the uplink's address only, not the egress interface's, and the kernel's limit on ICMP errors held them back.

## Done when
The three pass on a Mac and on Linux, and a full lab on a Mac is green.

## Log
- 2026-12-29 created in backlog, from the first full lab on a Mac
- 2026-12-29 backlog → in-progress — owner: agent-tp-444, branch: tp-444-container-tests-on-a-mac
- 2026-12-29 in-progress → review — the three pass on a Mac (Docker Desktop 4.103) and on Linux; a wrong capability number fails them on a Mac. Two reviews, no defect found. Not run here: the full lab on a Mac
- 2026-12-29 review → in-progress — the full lab on a Mac still fails in `TestEgressInterface/supervisor`
- 2026-12-29 in-progress → review — `TestEgressInterface` passes on a Mac and on Linux, and fails in both modes without the rule that drops the late packets. Two reviews of this part, nothing found. Not run here: the full lab on a Mac
- 2026-12-29 review → done — the full lab on a Mac is green: 2,732 passes in 3m55s on the final commit; diff read whole
