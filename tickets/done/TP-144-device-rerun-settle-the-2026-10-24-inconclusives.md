---
id: TP-144
title: "Device re-run: the boot trace and the pf skip listing"
milestone: M2
area: tests
stream: verification
repo: thinkpol-vpn
size: S
needs_human: macos
depends_on: [TP-140, TP-141]
refs: [D6, N2, RR12]
owner: ""
branch: ""
---

## Goal
One short owner session on the Mac produces the evidence TP-142 and TP-143 need: the boot trace of a connect-on-boot reboot and pfctl's listing of a skipped interface.

## Scope
**The checklist** (each item's result goes into Notes, and into the ticket it serves):
- `set skip on lo` and `set skip on lo0`, each with `pfctl -s Interfaces -v` and health recorded (for TP-143).
- The connect-on-boot reboot with the Wi-Fi link recorded before and after; the crash trace (TP-141) and `runs` under launchctl read after it (for TP-142).

**Device kit prerequisites**, fixed before the session:
- a link-state record (the physical interface's status and network) with every snapshot;
- the corrected Expect lines (the exempt table's link-scoped count under a preset with `local`, the log lines the code really writes after a wake and at start, the session's own groups rather than `id -Gn`).

**The runbook format** (owner's request):
- a navigation table with links at the top;
- one linear path, no branches to jump between;
- each step as **Do** / **What happens** / **Expect**;
- every command in a code block.

## Out of scope
- Fixing what the run finds: each finding goes to its ticket (TP-142, TP-143) or a new one.
- The other 2026-10-24 inconclusives and their kit prerequisites: TP-180 (after the MVP).
- The native-IPv6 leak paths: TP-096, blocked on a network with native IPv6.
- The device kit itself stays outside the repo; this ticket records its results, not its code.

## Acceptance
- [x] the kit prerequisites are met by the devicetest harness: it records the link before and after the reboot; the 2026-10-24 kit they were written for is replaced (owner, 2026-12-01)
- [x] each checklist item has a result in Notes (PASS, FAIL or a reason), with its evidence named by step
- [x] the results are copied into TP-142 and TP-143, and new findings are filed and named in the Log

## Notes
- **Order (owner, 2026-10-24).** In the before-M2 list (wave 2): done before the M2 lanes start. The phase rule says macOS refactors end with a clean device run, and the 2026-10-24 run came back with two FAILs and several INCONCLUSIVEs.
- **Dependencies.** Depends on TP-140 and TP-141, which change what the run checks (health with no link, the crash trace). TP-142 and TP-143 depend on this run, not the reverse: they read its results.
- **Why each item (device evidence, the 2026-10-24 macOS device run):**
  - step 20's `set skip on lo` showed no skip line at all;
  - the connect-on-boot reboot had no Wi-Fi link, unnoticed, and the agent crashed once (exit 2).
- Evidence stays private: Notes name steps and results, never local paths, hostnames or addresses.
- Split 2026-11-07 (owner's MVP cut): the other 2026-10-24 inconclusives (the stop, exit-address checks, the corrupt route record, the quick pass, health with no link, the overlay ping, the second network, TP-082's first run) and their kit prerequisites moved to TP-180.
- Owner, 2026-11-09: the device evidence comes from the Mac session in the M2 acceptance run (TP-029); a defect found there is fixed before M2 closes, possibly with a second short session.

- **Results (the M2 device sittings on a Mac, macOS 26: 2026-11-29, its follow-up the same day, and 2026-11-30; each judged by two reviewers).**
  - `set skip on lo`, `pfctl -s Interfaces -v`: recorded, no interface marked. The 2026-11-29 follow-up sitting, the TP-143 run: the listing after the load has no `(skip)` line at all, as on 2026-10-24. The first 2026-11-29 sitting recorded nothing: the harness's pre-check refused every skip load (fixed by TP-291), so no skip reached pf.
  - `set skip on lo0`, `pfctl -s Interfaces -v`: PASS, listed as `lo0 (skip)` (and by `-vv`), with pf disabled. The 2026-11-29 follow-up sitting, the TP-143 run, and the 2026-11-30 Mac sitting, the TP-096 and TP-143 runs. After the undo's reload of /etc/pf.conf no `(skip)` is listed; on 2026-11-30 both runs restored CLEAN with no reboot (TP-293).
  - Health beside those two listings: not recorded; the judges name no health reading taken while lo or lo0 was skipped. What a skip does to health was measured instead in the 2026-11-30 Mac sitting, the TP-294 run (stf0 skipped, service disconnected, kill switch on): kill switch not enforced, `apply_failed`, `kill_switch_not_enforced`; enforced again after the undo. The guard's side of a skip is covered by unit tests only.
  - The connect-on-boot reboot: PASS, no crash. The first 2026-11-29 sitting, the TP-142 reboot: launchctl `runs = 1`, last exit code `(never exited)`; the node came back connected with connect-on-boot on, and browsing worked.
  - The Wi-Fi link before and after that reboot: PASS. The same reboot: the Wi-Fi interface recorded active before and after, on the same network, with the default route through it after. The agent's first log line came about 3 s before Wi-Fi had its IPv4 address (read from the boot log, timing inferred), close to the 2026-10-24 condition.
  - The crash trace after it: empty, as expected with no crash: diag's last run has no lines. The trace itself works: the same sitting's TP-141 check (a SIGQUIT under the service) showed it in status and diag, and a clean restart cleared it.
- **Box 1 (kit prerequisites).** The kit lives outside the repo. The reboot step recorded the link state before and after, but the judged evidence shows neither a link-state record with every snapshot nor the corrected Expect lines (the 2026-11-29 judges found an Expect gap instead: `dns_not_protected` on a Mac with DNS set by hand, now TP-292), and no judge assessed the runbook's format. So the box stays open.
- **Box 1 (owner, 2026-12-01).** Met by the devicetest harness, which records the link before and after the reboot; the 2026-10-24 kit the prerequisites were written for is replaced.

## Log
- 2026-10-24 created in backlog (2026-10-24 macOS device run and code-health review: before-M2 list)
- 2026-10-24 docs: slotted in the pre-M2 phase (wave 2)
- 2026-11-07 split (owner's MVP cut): only TP-142's boot trace and TP-143's pfctl listing stay; the rest → TP-180
- 2026-11-09 notes: device evidence comes from the M2 acceptance session (owner)
- 2026-12-01 results of the M2 device sittings (2026-11-29, its follow-up, 2026-11-30) written into Notes, box 2 ticked; copied into TP-142 and TP-143
- 2026-12-01 findings from those sittings already filed: TP-291 (the harness's skip pre-check), TP-292 (`dns_not_protected` names its cause), TP-293 (the plans skip lo0), TP-294 (the kill switch notices a skip); the others aren't filed yet, so box 3 stays open
- 2026-12-01 box 1 stays open: the judged evidence doesn't show the link-state record with every snapshot or the corrected Expect lines (Notes); stays in backlog
- 2026-12-01 box 1 reworded and ticked: the devicetest harness meets the kit prerequisites (owner, 2026-12-01)
- 2026-12-01 the remaining findings of the M2 device sittings filed as TP-295; box 3 ticked
- 2026-12-01 backlog → done — every box ticked
