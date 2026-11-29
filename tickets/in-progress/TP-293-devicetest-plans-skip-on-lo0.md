---
id: TP-293
title: "Devicetest plans: skip on lo0, not lo"
milestone: M2
area: lab/devicetest
stream: verification
repo: thinkpol-vpn
size: S
depends_on: []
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
- [ ] tp096 loads `set skip on lo0`; title, comments and the expected listing updated (`TestTheTP096ListingIsEverythingTheRunMayDo`)
- [ ] tp143 has no `lo` step and keeps the `lo0` step; its comments and TP-143's Log record the answer (`TestTheTP143ListingIsEverythingTheRunMayDo`)
- [ ] text outside the frozen core that says pf never lists a skip corrected to the measured fact
- [ ] product code relying on the old belief listed in Notes as findings, unchanged
- [ ] the frozen core untouched: FROZEN unchanged, `TestTheSafetyCoreIsFrozen` passes; its doc.go paragraph noted as a follow-up
- [ ] TP-048: one dated Log line, nothing else changed
- [ ] `go test ./lab/devicetest/...` on the Mac, `make lint`, `make test` and `make lab-gotest PKG=./lab/devicetest/...` pass
- [ ] device check: the next sitting's TP-096 and TP-143 runs show the changed skip steps and restore CLEAN in their last lines (checklist in Notes)

## Notes
- **Measured (device run on macOS 26, 2026-11-29).** `set skip on lo0`, loaded with /etc/pf.conf, is listed by `pfctl -s Interfaces -v` (and `-vv`) as `lo0 (skip)`, even with pf disabled. `set skip on lo` (the interface group's name) marks nothing: no interface is listed as skipped. So TP-096's skip step (`plan.PfSkip("lo")`) could show neither its skip nor its undo, and the harness's restore ended LEFT ("pf listed no skipped interface"); only a reboot closed the run. TP-143's plan had the same `lo` step before its `lo0` step. The pf-skip pre-check let every load through in that run; no load was refused.

## Log
- 2026-11-29 created in backlog (device run on macOS 26: the plans' skip on lo can't be read; owner approved)
- 2026-11-29 backlog → in-progress — owner: agent-tp293, branch: tp-293-plan-lo0
