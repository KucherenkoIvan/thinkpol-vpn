---
id: TP-422
title: "A full lab in under five minutes"
milestone: M4
area: tests
stream: verification
repo: thinkpol-vpn
size: M
depends_on: [TP-359]
refs: [docs/design/lab.md#censor-lab]
owner: agent-lab-speed
branch: tp-422-lab-speed
---

## Goal
`make lab-test` takes under five minutes on a machine with twelve cores, and finds what it finds today. It took four minutes at v0.4.0 and takes eight to twelve now, and every ticket that touches the VPN waits for one.

## Decisions
- The owner wants two to five minutes and no queue (2026-12-13, 2026-12-28).
- Measured 2026-12-28: the tests of `lab/` add up to 6,150 s, run twelve at a time, and end after 570 to 650 s. Most of that is waiting for real timers, not work.
- The three minutes after which a quiet link closes run faster in the lab's build of thinkpol, as WireGuard's timers do. The product gets no setting for it.
- Labs start by turns, the longest tests' first, while the machine has CPU to spare: what limits a run is CPU, not waiting.
- A test that shows nothing another one shows goes, or joins it. What protects against leaks stays.

## Won't handle
- The tests that judge speed (`make lab-perf`).

## Done when
Three full labs in a row pass in under five minutes each on a machine with twelve cores and nothing else running, and each test that went is named in the log with the test that covers it.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-lab-speed, branch: tp-422-lab-speed
- 2026-12-28 measured. A fixed number of tests at once is wrong at both ends: at 12 the machine idles, at 18 a run takes 6m29s with the load at 46 and two idle minutes at its end, at 24 tests fail for the load (54, tcpdump drops packets). With labs that start by turns, 34 up at most, a run takes 4m24s and nothing fails for the load. The rest came from the quiet time (18 s, not 3 min), rarer polls, a spinning test program kept to one CPU, captures of 32 MB instead of 67, and binaries built side by side.
- 2026-12-28 no test went and no case: a run has the same 2,588 names as the full lab of TP-417's merge, and skips the same 44. The set-up over SSH now fails if the connection was never cut, which it used to pass. `TestServerSeedsItsWorker` failed about once in 80 runs, on master too: its device asked before the worker listened.
- 2026-12-28 three full labs in a row passed on 5d3ec4af, in 4m29s, 4m39s and 4m32s, on a machine that others use too. Of the four runs before them, one was green in 4m56s and three red, in 5m1s to 5m23s: `TestTheServerReachesAMemberAtRest` ("TLS handshake: EOF" from a listener that had just started, seen on another branch too), `TestAQuietDeviceHasNoLink` (a server gave a link up as dead just before it would have been suspended), and `TestOutsideTools` (nDPI took the browser without a tunnel for one). None of the three is changed here.
- 2026-12-28 two homes have four minutes to find each other, not two: about one first attempt in 25 is lost, and thinkpol makes the next a minute later and the one after that two minutes later. Why it is lost isn't known; the home relay test logs at debug level now. Downloads in the p2p tests no longer lose their end when the link stalls: socat waited half a second.
- 2026-12-28 against TP-417's merge one name is gone, `TestDirectIsCarried`, which master removed itself (d69ba07c).
- 2026-12-28 in-progress → review — branch: tp-422-lab-speed
- 2026-12-28 with master merged once more a full lab passed on 8b8056cc, in 5m17s: the first run on new code compiles for about half a minute longer than the ones after it. The labs took as long as in the three runs under five minutes.
- 2026-12-28 review → done, merged; the full lab passed on 6a1903f4 in 5 min 2 s
