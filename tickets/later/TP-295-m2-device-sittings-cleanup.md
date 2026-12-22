---
id: TP-295
title: "Cleanup from the M2 device sittings: the guard's skip read, the safety core's lo comments, and four loose ends"
milestone: later
area: dataplane/firewall
stream: core
repo: thinkpol-vpn
size: M
needs_human: macos
depends_on: [TP-294]
refs: [D4, RR12, RR43, RR57]
owner: ""
branch: ""
---

## Goal
The six small findings of the M2 device sittings on a Mac (2026-11-29 and 2026-11-30) that no other ticket owns are fixed, measured or written down, so none of them is lost after M2.

## Scope
1. **The IPv6 guard's skip read.** The guard's reading of pf's skip list (`readBypass`, `internal/dataplane/firewall/guard_darwin.go`) takes an empty listing as "no skip". TP-294's kill switch fails closed on a listing without lo0. Make the guard do the same, with a test.
2. **The frozen safety core's lo comments.** The core's doc and comments (`lab/devicetest/safety/doc.go`, `pfskip_darwin.go`, `pf_darwin_test.go`) still say a skip on `lo` covers lo0. Measured on a Mac (TP-143, TP-293): `set skip on lo` lists no skipped interface. Fix them at the next safety-core ticket, following the core's freeze rule.
3. **A group-name skip.** Whether pf still skips the members of a group-name skip (`set skip on lo`) was never measured: RR12 and RR57 call it unmeasured. Measure it on a device.
4. **`status` with the service down.** In a Mac sitting on 2026-11-29, `thinkpol status` printed a raw gRPC `Unavailable` error instead of the `service_down` refusal while the service was down. Find the path that skips the mapping and map it, with a test.
5. **A member re-added to the access group.** In a Mac sitting on 2026-11-29, a member re-added to the access group was refused for more than 60 s once; it wasn't seen again. RR43 doesn't mention it. Measure it, or document it in RR43.
6. **TP-048's rows 6 and 12.** TP-048's pf state-line format (its row 6) was never seen on a device, and its row 12 (forwarded traffic) was skipped; TP-048 has no box for either. Record them in TP-048 as open, or measure them.

## Out of scope
- The kill switch's own skip check: TP-294 (done).
- The plans' skip on lo0 and the harness's skip pre-check: TP-293, TP-291 (done).
- The other 2026-10-24 inconclusives: TP-180.

## Acceptance
- [ ] item 1: the guard fails closed on a skip listing without lo0, with a mutation-checked test
- [ ] item 2: the safety core's doc and comments no longer say `lo` covers lo0, changed under the core's freeze rule
- [ ] item 3: a device measurement of a group-name skip is recorded in Notes, and RR12/RR57 updated
- [ ] item 4: `thinkpol status` with the service down prints the `service_down` refusal, with a test
- [ ] item 5: the re-added member's refusal is measured or documented in RR43
- [ ] item 6: TP-048's rows 6 and 12 are recorded in TP-048 or measured
- [ ] `make lint`, `make test` pass

## Notes
- Filed from TP-144's findings (owner, 2026-12-01). Items 3, 5 and 6 may need a Mac sitting; items 1, 2 and 4 don't.

## Log
- 2026-12-01 created in backlog (findings of the M2 device sittings, from TP-144; owner)
- 2026-12-22 backlog → later: a rare case with no known real problem behind it; items 1 and 4 moved to TP-205 and TP-308
