---
id: TP-293
title: "Devicetest plans: skip on lo0, not lo"
milestone: M2
area: lab/devicetest
stream: verification
repo: thinkpol-vpn
size: S
depends_on: [TP-291]
refs: [RR12, RR57]
needs_human: macos
owner: "agent-tp293"
branch: "tp-293-plan-lo0"
---

## Goal
The TP-096 and TP-143 device-test plans load a skip that pf lists, so the harness can read the skip and its undo, and a normal run ends CLEAN without a reboot. Comments and docs outside the frozen safety core that say pfctl never lists a skipped interface say what a device run on macOS 26, 2026-11-29 measured instead.

## Scope
1. **tp096** (`lab/devicetest/plans/tp096.go`): the skip step loads `set skip on lo0`, not `lo`. Its title, comments and the expected listing (`lab/devicetest/main_test.go`) follow.
2. **tp143** (`lab/devicetest/plans/tp143.go`): the `lo` step goes, so a normal run ends CLEAN without a reboot; the `lo0` step stays. The plan's comments and TP-143's Log record the answer: a skip on lo marks nothing, a skip on lo0 is listed.
3. **Stale text outside the frozen core**: `internal/dataplane/firewall/doc.go` and any other non-frozen place that says pf never lists a skip, each corrected to the measured fact. Product code that relies on the old belief is listed in Notes as a finding and not changed here.
4. **The frozen core's doc.go** (`lab/devicetest/safety/doc.go`, the "Mac whose pfctl marks no skipped interface" paragraph) is not touched: changing it moves FROZEN. Noted as a follow-up for the next core ticket.
5. **TP-048** gets one dated Log line saying its "never showed `(skip)`" note is superseded by this ticket; nothing else in the done ticket changes.

## Out of scope
- Any change to `lab/devicetest/safety` (FROZEN): the next core ticket.
- Product changes the findings point at (the kill switch reading skips, the guard and a skip on a group name): their own tickets, if the owner wants them.
- TP-096's and TP-143's own remaining work.

## Acceptance
- [x] tp096 loads `set skip on lo0`; title, comments and the expected listing updated (`TestTheTP096ListingIsEverythingTheRunMayDo`)
- [x] tp143 has no `lo` step and keeps the `lo0` step; its comments and TP-143's Log record the answer (`TestTheTP143ListingIsEverythingTheRunMayDo`)
- [x] text outside the frozen core that says pf never lists a skip corrected to the measured fact
- [x] product code relying on the old belief listed in Notes as findings, unchanged
- [x] the frozen core untouched: FROZEN unchanged, `TestTheSafetyCoreIsFrozen` passes; its doc.go paragraph noted as a follow-up
- [x] TP-048: one dated Log line, nothing else changed
- [x] `go test ./lab/devicetest/...` on the Mac, `make lint`, `make test` and `make lab-gotest PKG=./lab/devicetest/...` pass
- [x] device check: the next sitting's TP-096 and TP-143 runs, on a build with TP-291, show the changed skip steps and restore CLEAN in their last lines, or REBOOT with pf still listing lo0's skip after the reload, recorded as the answer (checklist in Notes)

## Notes
- **Measured (device run on macOS 26, 2026-11-29).** `set skip on lo0`, loaded with /etc/pf.conf, is listed by `pfctl -s Interfaces -v` (and `-vv`) as `lo0 (skip)`, even with pf disabled. `set skip on lo` (the interface group's name) marks nothing: no interface is listed as skipped. So TP-096's skip step (`plan.PfSkip("lo")`) could show neither its skip nor its undo, and the harness's restore ended LEFT ("pf listed no skipped interface"); only a reboot closed the run. TP-143's plan had the same `lo` step before its `lo0` step. That run was on a build with TP-291's pre-check fix, which let every load through: on that build no load was refused.

- **Corrected here.** `internal/dataplane/firewall/doc.go`: the guard's bypass list (the skip on lo0 is listed, a skip on lo marks no interface, and the guard can't see what that skips) and the kill-switch paragraph (pfctl lists a skip on an interface's own name and nothing for a skip on a group's name; whether pf still skips the group's members wasn't measured; the kill switch doesn't read the listing). RESIDUAL-RISKS.md RR57: the same clause. The plans' comments in `lab/devicetest/plans/tp096.go` and `tp143.go`.
- **Finding 1 (product code, not changed): the kill switch doesn't read skips.** `internal/dataplane/firewall/killswitch_darwin.go` doesn't look at `pfctl -s Interfaces -v`: TP-048 decided so because pfctl "never showed `(skip)` on a device" (TP-048 Notes, the firewall doc's kill-switch paragraph, RR57). pfctl does list a skip on an interface's own name, so `SkippedNames` could report one for the kill switch too.
- **Finding 2 (product code, not changed): the guard and a skip on a group name.** The guard (`checkBypass` and `readBypass` in `guard_darwin.go`, `SkippedNames` in `pfctl_darwin.go`) reports every name listed `(skip)` but lo0 and the tun, and doesn't take an empty listing as "can't tell", so it doesn't rest on the old belief, and the run's listing of lo0 shows it works for a skip on an interface's own name. But a skip on a group's name (`lo`, or a group such as `utun`) is listed for no interface: if pf skips the group's members, the guard sees nothing and health stays ok. Whether macOS pf applies a skip on a group name wasn't measured. RR12's "a skipped interface is reported" holds for a skip on the interface's own name only.
- **Follow-up for the next core ticket (FROZEN, not touched here).** `lab/devicetest/safety/doc.go`, the paragraph starting "On a Mac whose pfctl marks no skipped interface (the one in the first device run)": the macOS 26 run's pfctl marks a skip on lo0. Same belief in the core's comments: `pfskip_darwin.go` (the type's doc, "`set skip on lo` skips lo0"; undo's doc, "the kernel's prefix rule lists `set skip on lo` as lo0") and `pf_darwin_test.go` (`TestTP096sSkipOnLoIsUndoneThoughTheKernelListsLo0`, `skipRun`'s "a TP-096 run whose `set skip on lo`"): the listing for a skip on lo marks nothing.
- **Merging beside TP-291.** TP-291's branch (in review) changes the undo text in the same `TestTheTP096ListingIsEverythingTheRunMayDo` condition; whoever merges second keeps `"set skip on lo0"` and TP-291's undo text.
- **Device runs need TP-291 too.** The device check works only on a build that contains both TP-291 and TP-293: without TP-291's pre-check fix the frozen core refuses every skip load on a stock Mac, and nothing is measured.
- **Device checklist (the next sitting, on a build with TP-291 and TP-293).**
  1. Run the TP-096 plan. Expect the last line to count 2 of 2 steps, the second `skip-on-lo0`, and the restore CLEAN, with no reboot. In `steps/02-skip-on-lo0/`, the `pfctl -s Interfaces -v` after the load lists `lo0 (skip)`, and the one after the undo lists no `(skip)`.
  2. Run the TP-143 plan. Expect the last line to count 2 of 2 steps (`stock`, `skip-on-lo0`) and the restore CLEAN, with no reboot.
  3. Two outcomes are honest, and either is the answer. Expected: the restore says CLEAN. If pf still lists `lo0 (skip)` after the undo reloads /etc/pf.conf, the core says REBOOT, a reboot closes the run, and that outcome is itself the answer to record (pf keeps a skip across a reload of /etc/pf.conf).
  4. Record both last lines here, and which outcome each run had, and tick the device box.

## Log
- 2026-11-29 created in backlog (device run on macOS 26: the plans' skip on lo can't be read; owner approved)
- 2026-11-29 backlog → in-progress — owner: agent-tp293, branch: tp-293-plan-lo0
- 2026-11-29 tp096 skips lo0 (title "a skip on lo0, undone", step `skip-on-lo0`); tp143 keeps `stock` and `skip-on-lo0`, its `lo` step dropped; firewall doc.go (guard bypass list, kill switch) and RR57 corrected; one Log line each in TP-143 and TP-048
- 2026-11-29 mutations, each failed its test and was restored: tp096 back to `PfSkip("lo")` (TestTheTP096ListingIsEverythingTheRunMayDo); a `lo` step put back into tp143 (TestTheTP143ListingIsEverythingTheRunMayDo); tp143's lo0 undo dropped (TestTheTP143ListingIsEverythingTheRunMayDo)
- 2026-11-29 runs on f598dc45: `go test ./lab/devicetest/...` on the Mac ok; `make lint` exit 0; `make test` exit 2, only lab/labctl's TestGotestSkipAndTimes and TestGotestRunsNodelessPackagesOnTheHost (the Mac temp-dir path failure, also on rewrite 5ac353c8), and lab/labctl with TMPDIR resolved ok; `make lab-gotest PKG=./lab/devicetest/...` exit 0 (5 packages); TestTheSafetyCoreIsFrozen passes, lab/devicetest/safety unchanged against rewrite
- 2026-11-29 not verified: the plans on a Mac (device box open, checklist in Notes), including whether pf drops lo0's skip on the undo's reload of /etc/pf.conf, which a CLEAN restore needs
- 2026-11-30 in-progress → review
- 2026-11-30 review round 1: depends_on TP-291, and the device runs need a build with TP-291 and TP-293 (Notes, the device box); firewall doc.go and RR57 narrowed (a skip on lo0 listed, one on lo lists nothing, the group's members unmeasured); TP-096's oracle checks the plan's changes (only a skip on lo0) and, on a Mac, one load and one undo; lab/devicetest/doc.go's example and run_test.go's refusal text say lo0; the checklist names both honest outcomes (CLEAN expected; REBOOT with lo0's skip kept across the reload is the answer)
- 2026-11-30 mutations, each failed TestTheTP096ListingIsEverythingTheRunMayDo and was restored: `Do(PfSkip("lo"))` first in tp096's stock step; the same last in the stock step, which the round-0 oracle passed
- 2026-11-30 runs: `go test ./lab/devicetest/...` on the Mac ok; `make lint` exit 0; `make lab-gotest PKG=./lab/devicetest/...` exit 0 (5 packages); TestTheSafetyCoreIsFrozen passes, lab/devicetest/safety unchanged against rewrite
- 2026-11-30 device run on a Mac (macOS 26), 2026-11-30, on a build with TP-291 and TP-293: TP-096 ran 2 of 2 steps, restore CLEAN; TP-143 ran 2 of 2 steps (`stock`, `skip-on-lo0`), `lo0 (skip)` listed after the load and gone after the plan's undo, restore CLEAN; no REBOOT was needed for either; judged by two reviewers with no failures; device box ticked
- 2026-11-30 review → done — merged into rewrite
