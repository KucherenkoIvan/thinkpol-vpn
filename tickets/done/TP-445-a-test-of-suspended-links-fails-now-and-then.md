---
id: TP-445
title: "A test of suspended links fails now and then"
milestone: M5
area: dataplane
stream: verification
repo: thinkpol-vpn
size: S
depends_on: [TP-436]
refs: []
owner: agent-suspended-links
branch: tp-445-suspended-links-test
---

## Goal
`TestALinkBeingSuspendedTellsOfNoNewNeighbor` fails only when a suspended link is wrong.

## Notes
- It fails in about one of 60 runs on master, over a stream and over datagrams alike: "0 probes; told of 8 links, then of 8". No goodbye reached the phone in those runs.
- **The product is right.** The far end calls the link suspended as soon as the goodbye reaches it, and its answer needs the way back. The test looked as soon as both far ends said so, when no answer had arrived yet.
- The order, 5 ms each way: the phone's goodbye to S2 at 0 ms, to S1 at 4.1 ms; S2 and S1 answer at 5 and 9.1 ms; the test looks at 9.1 ms; the answers arrive at 10 and 14.1 ms. It takes two goodbyes less than one way's time apart: mostly the second goes much later, and the first answer has been counted by then.
- In the tests a phone's links now count as suspended only once they are closed too, at both ends. `TestWhatIsNoFailure` could look too early in the same way, and would have missed a failure noted at the close.
- **Found on the way, a fault of the product:** a link that came up told those who wait for it before the neighbor's state said Up, so a refresh could end with the state still Connecting or Down. `TestARefreshDialsALinkThatFailedWithoutItsWait` failed on it in 44 of 2000 runs with two cores.

## Won't handle
- A refresh that finds a link dead may end just before the state says so. The change is reported right after.
- No test forces the order in which a link that comes up settles the state and wakes its dial: that would hang on a log line. The refresh test finds it in repeated runs.

## Done when
The order of events behind it is known and written here, a test forces it, and 500 runs pass.

## Log
- 2026-12-29 created in backlog, seen while TP-444 was checked
- 2026-12-29 backlog → in-progress — owner: agent-suspended-links, branch: tp-445-suspended-links-test
- 2026-12-29 in-progress → review. The test forces the order and passes 500 runs over both kinds of link; with the product broken by hand it fails. The refresh test passes 2000 runs. The two reviews are answered. `make lint`, `make test`, the race run of the tests near the change and `TestAQuietDeviceHasNoLink` pass; the full lab has not run
- 2026-12-29 review → done — full lab green on the merged tree (2,732 passes in 3m55s on a Mac). The one before it, on the Linux machine, was red in three tests about time while that machine stood still (TP-438); all three pass here. Diff read whole
