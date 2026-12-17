---
id: TP-342
title: "The device-test kit's advice to clear the guard is `thinkpol rollback`"
milestone: M3
area: lab/devicetest
stream: verification
repo: thinkpol-vpn
size: S
depends_on: [TP-311]
refs: []
needs_human: macos
owner: "agent-tp-342"
branch: "tp-342-kit-advises-rollback"
---

## Goal
What the device-test kit tells the tester to run when thinkpol's guard is left behind works on a Mac without a `config.json`. Today it says `thinkpol up -connect=false`, then stop it, which exits 78 there since TP-311.

## Scope
- The two texts of the frozen safety core that say it, `waitGuardReleased` (lab/devicetest/safety/settle_darwin.go) and `nextGuard` (surfaces_darwin.go), say `sudo thinkpol rollback` instead. Text only, no behaviour.
- `FROZEN` as `TestTheSafetyCoreIsFrozen` prints it.

## Out of scope
- The core's `lo` comments: TP-295.

## Acceptance
- [x] both texts name `sudo thinkpol rollback`, and no text of the kit names `thinkpol up -connect=false`
- [x] `FROZEN` is updated for those two files alone, its imports unchanged
- [x] the core's tests pass in the lab (safety doc.go, "Frozen")
- [ ] one `devicetest selftest` on a Mac passes before the merge (safety doc.go, "Frozen"), or the owner waives it — waived by the owner 2026-12-17, not run (Notes)

## Notes
- Owner, 2026-12-17: the change of the two texts is approved (safety doc.go, "Frozen").
- `rollback` clears the same guard, read in the code: it clears the route table's leftovers with the guard (`DeviceHost.clearRouteTable`), whose `Close` flushes the anchor and releases the reference the record names (`pfctl -X`), then removes the record. That is the record the kit reads (`firewall.GuardReferenceHeld`, the same directory). It needs no `config.json`. It also removes the kill switch and records this boot disconnected, and is refused while an agent runs; the kit waits for none to run first.
- Decision (owner, 2026-12-17): merge without the device self-test run safety doc.go ("Frozen") asks for before a change to the core merges; the change is two texts, no behaviour, as for TP-283. The self-test box stays open: waived, not run.
- Checklist for the owner, before the merge: one `devicetest selftest` on a Mac, built from this branch, ends `selftest ok` and CLEAN. Or the owner waives it, as for TP-283: two texts change, no behaviour.

## Log
- 2026-12-17 created in backlog (found by TP-311)
- 2026-12-17 backlog → in-progress — owner: agent-tp-342, branch: tp-342-kit-advises-rollback; both texts changed, `FROZEN` updated for settle_darwin.go and surfaces_darwin.go, imports unchanged; no plan pins the core; `go test ./lab/devicetest/...` on a Mac exits 0
- 2026-12-17 checks on 652bb7ba (only this ticket changes after it): `make lint` 0, `make test` on Linux 0, `make lab-gotest PKG=./lab/devicetest/...` 0 (5 packages, none cached; the core's 45.9 s). Not verified: the device self-test, the owner's to run or waive
- 2026-12-17 in-progress → review
- 2026-12-17 review → done: merged into master on the owner's go; the device self-test waived by the owner 2026-12-17 (text only, as for TP-283), not run, its box left open (Notes)
