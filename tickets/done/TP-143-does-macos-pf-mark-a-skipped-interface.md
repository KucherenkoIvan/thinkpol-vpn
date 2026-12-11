---
id: TP-143
title: "macOS guard: does pf mark a skipped interface at all?"
milestone: M2
area: dataplane/firewall
stream: core
repo: thinkpol-vpn
size: S
needs_human: macos
depends_on: [TP-144]
refs: [RR12, D6, docs/design/security.md#ipv6]
owner: agent-tp-143
branch: tp-143-recorded-skip
---

## Goal
What RESIDUAL-RISKS.md says about a skipped interface on macOS is true. Either the guard really sees `set skip on` and reports it, or the claim is corrected and the gap is named.

## Scope
- On the device `pfctl -s Interfaces -v` printed bare names, with no `(skip)` and no counters, even after `set skip on lo`. The guard's `SkippedNames` (`internal/dataplane/firewall/pfctl_darwin.go` ~230–248) matches only `<name> (skip)`, so it may never see a skip on this macOS.
- Find out: TP-144's device re-run loads `set skip on lo0` too (the real interface, not only the `lo` group name) and records `pfctl -s Interfaces -v` and health.
- If pfctl never shows a skip, read the skip set some other way (another pfctl listing, `-s info`, an ioctl through pfctl's own output; no cgo) and test it on the recorded listing.
- Or, if there is no way to read it, correct RESIDUAL-RISKS.md RR12 and `firewall/doc.go` (~181), which claim a skipped interface is reported within about 10 s, and say the skip is unseen, as RR12 already does for a quick pass inside an earlier anchor.

## Out of scope
- Undoing another program's skip: TP-126 decided the guard reports, never undoes.
- The native-IPv6 leak paths: TP-096.

## Acceptance
- [x] TP-144's run records `pfctl -s Interfaces -v` after `set skip on lo` and after `set skip on lo0`, written into Notes
- [x] either: a skip is read and reported on a recorded listing (a unit test on the sanitized fixture), or RR12 and `firewall/doc.go` say the skip isn't seen
- [x] `make lint`, `make test` pass (Mac: lab/labctl's known TP-286 failures only; these darwin tests pass)

## Notes
- **Order (owner, 2026-10-24).** In the before-M2 list (wave 3): done before the M2 lanes start. RR12 is a published safety claim, and TP-048's kill switch is built on the same pf reads.
- **Device evidence (the 2026-10-24 macOS device run, steps 1, 6 and 20).** The listing was identical before connecting, with the guard applied, and after `set skip on lo`: bare names, no `lo (skip)` and no marked `lo0`. Health stayed ok at 20 s and 77 s. The listings are in TP-096's Notes.
- TP-096 recorded the listing and ticked its box; the question whether macOS marks skips at all moved here.
- Depends on TP-144 for the `lo0` run.
- Owner, 2026-11-09: the device evidence comes from the Mac session in the M2 acceptance run (TP-029); a defect found there is fixed before M2 closes, possibly with a second short session.

- **Device results (TP-144; macOS 26; each sitting judged by two reviewers).**
  - After `set skip on lo`: the 2026-11-29 follow-up Mac sitting, the TP-143 run: `pfctl -s Interfaces -v` lists no `(skip)` line; no interface is marked, lo0 included.
  - After `set skip on lo0`: the same run and the 2026-11-30 Mac sitting, the TP-143 run: the listing shows `lo0 (skip)` (and `-vv` too), with pf disabled; after the undo's reload of /etc/pf.conf no `(skip)` is listed, and the 2026-11-30 run restored CLEAN with no reboot.
  - The first 2026-11-29 sitting recorded no skip: the harness's pre-check refused both loads (fixed by TP-291).
  - So pfctl marks a skip on an interface's own name, and the guard's `SkippedNames` can read it; a skip on a group's name lists nothing, and whether pf still skips the group's members wasn't measured.

## Log
- 2026-10-24 created in backlog (2026-10-24 macOS device run, step 20: before-M2 list)
- 2026-10-24 docs: slotted in the pre-M2 phase (wave 3)
- 2026-11-09 notes: device evidence comes from the M2 acceptance session (owner)
- 2026-11-29 answered by TP-293 (device run on macOS 26, 2026-11-29): a skip on lo0 is listed as `lo0 (skip)` by `pfctl -s Interfaces -v` and `-vv`, even with pf disabled; a skip on lo (the group's name) marks no interface. The plan's `lo` step is dropped, its `lo0` step kept
- 2026-12-01 device results from TP-144 (the 2026-11-29 follow-up and 2026-11-30 Mac sittings, the TP-143 runs) written into Notes; box 1 ticked
- 2026-12-01 box 2 stays open: rewrite has `SkippedNames` tests on hand-written listings only (testdata/pfctl/interfaces-v.txt), none on a recorded listing with a skip; needs a unit test on the sanitized `lo0 (skip)` listing recorded on a Mac (and RR12 naming the group-name case, as RR57 does); box 3 follows that change
- 2026-12-01 backlog → in-progress — owner: agent-tp-143, branch: tp-143-recorded-skip
- 2026-12-01 box 2: testdata/pfctl/recorded-interfaces-v-lo0-skip.txt (`pfctl -s Interfaces -v` after `set skip on lo0`, recorded on a Mac, macOS 26); TestTheRecordedListingsParse reads it as lo0 alone (SkippedNames), TestTheRecordedLo0SkipIsAllowed feeds it verbatim to the guard (readBypass, Apply) and the kill switch (Apply, checkSkipped): lo0 alone allowed, the same listing with en0 marked fails both naming en0; RR12 and doc.go say what was measured and cite RR57
- 2026-12-01 mutations, each failing the new tests, then restored: SkippedNames taking every line as skipped (ignoring the `(skip)` suffix); checkSkipped not exempting lo0; the guard's checkBypass not exempting lo0; the fake ignoring the verbatim listing
- 2026-12-01 box 3: Mac `make lint` exit 0; Mac `make test` exit 2, lab/labctl alone failing (TestGotestSkipAndTimes, TestGotestRunsNodelessPackagesOnTheHost: the known macOS failures, TP-286), firewall ok; `make test` on Linux exit 0
- 2026-12-01 in-progress → review
- 2026-12-01 review r1 fixes: RR12's When column says what was measured (a skip on lo0 listed even with pf disabled, on a Mac for lo0 only; any other interface unverified; a skip on `lo`, a group's name, marked no interface; its members' skip unmeasured), its Ticket column cites TP-293; doc.go cites RR12 and dates the fixture (2026-11-30, macOS 26, stdout of `pfctl -s Interfaces -v`, unedited), as the fixture comment does; the test is TestTheRecordedSkipListingIsReadAsListed with an `allowed` column; mutation re-run: the guard's checkBypass not exempting lo0 fails both subtests; Mac `go test ./internal/dataplane/firewall/...` exit 0, `make lint` exit 0, `GOOS=linux go vet ./...` exit 0
- 2026-12-01 review → done — merged into rewrite
