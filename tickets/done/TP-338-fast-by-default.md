---
id: TP-338
title: "reality is fast by default"
milestone: M3
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: M
depends_on: [TP-304, TP-310, TP-345]
refs: [docs/design/transports.md#transports]
owner: agent-tp-338
branch: tp-338-fast-by-default
---

## Goal
Packing small packets together (`coalesce`) is on by default for `reality`. In the lab it raised throughput from 223 to 691 Mbit/s.

## Decisions
- On by default (owner, 2026-12-23): a net gain, since `reality` doesn't look like a real browser with it off either.

## Won't handle
- Browsing and downloads over a slow or lossy link don't get faster: there the link is the limit, not the writer. They don't get slower either, measured with Linux at both ends. Windows is unmeasured: it has no unsent bound, so it batches only when its writer falls behind.
- `reality` still doesn't look like a browser: RR65 (rekeys, the 512-byte floor, the comb of sizes) and RR93 (the inner acks as records) stay.

## Done when
A new node gets the speed without a setting, and its record sizes are shown next to a real browser's bulk download.

## Notes
- TP-337's branch `tp-337-coalesce-gate-1` measured this against the lab's old censor. It is not merged; TP-345 replaces that censor.
- The numbers: docs/design/transports.md, "Beside a real browser" and "What a person waits for". TP-345's "browse 10 s against 28 s" was no slowdown: its rates counted records sent while Chrome was still starting. `TestOutsideTools` now counts from the page's first request to its last byte, as Chrome says.
- Without loss, where runs differ by tenths of a second, the first 5 pairs of runs: browsing 2.47 s with coalescing against 2.55, after 10 s of idle 2.44 against 2.50, 10 MB 5.99 against 6.10. Three later pairs ran beside a full lab run and were 1 to 2 s slower in both arms.
- At LAN speed through a relay, on a busy machine, 4 runs each: 214 to 570 Mbit/s against 127 to 195 one way, 302 to 504 against 123 to 185 the other; the ping beside it 4 to 11 ms against 10 to 15.
- A saturating upload at 5 Mbit/s and 100 ms, 4 runs each: 4.2 Mbit/s against 4.1, ping 155 ms against 172; at 2 Mbit/s 1.65 both, 258 against 247.
- What the owner's yes settled: TP-304's question 8 made the switch wait for a ticket that shapes partial records if half of them or more sat on the comb of whole-packet sizes and a browser's didn't. In the 20 Mbit/s download the median record (2,882 bytes) and the largest (10,032) are on it. That condition is dropped; the comb stays in RR65.
- The page loads were measured by `TestCoalescingPageLoads`, removed once it had answered: `git show 292b81a9:lab/coalesce_test.go`.
- Seen once in the lab, not from this change: a device on `udp` that restarts within seconds can have its new link dropped after half a second. The server still holds the old link, already suspect, takes the new traffic for the old link having moved, and closes it; the device is back 0.4 s later on the next endpoint.
- Went with the time before the default: `THINKPOL_LAB_COALESCE_ALL`, and `TestOutsideTools`' second `reality` row.
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-338-coalesce-gate-2-record-sizes.md`, `git show 6005a763:tickets/backlog/TP-337-coalesce-gate-1-censor-matrix.md`. Where they differ, this ticket wins.

## Log
- 2026-12-13 created in backlog (TP-304 design r5, approved by the owner 2026-12-13)
- 2026-12-13 docs: depends on TP-310 (owner, 2026-12-13: the order coalescing, configuration revision, Windows)
- 2026-12-17 from TP-304's review: the start of a transfer after an idle spell is judged too
- 2026-12-22 rewritten as one feature; absorbs TP-337
- 2026-12-23 backlog → in-progress — owner: agent-tp-338, branch: tp-338-fast-by-default; measured and built, but not merged before the owner says yes
- 2026-12-23 in-progress → review — reviewed by go-paranoid and Grok, answered. Lint, unit tests, `TestOutsideTools` and `TestCoalescingReachesEveryWriter` pass on the reviewed code; the full lab passed on f6303d44 with coalescing on by default. Not merged before the owner says yes.
- 2026-12-23 review → done: the owner's yes; merged to `master`
