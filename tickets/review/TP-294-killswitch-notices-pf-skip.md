---
id: TP-294
title: "macOS kill switch: notice a pf skip on any interface but lo0 and its utun"
milestone: M2
area: dataplane/firewall
stream: core
repo: thinkpol-vpn
size: S
depends_on: [TP-291]
refs: [D4, R2, RR57]
needs_human: macos
owner: "agent-tp-294"
branch: "tp-294-killswitch-skip"
---

## Goal
A pf skip on any interface but lo0 and the kill switch's utun (`set skip on en0`, from any tool or pf.conf) makes pf pass that interface's traffic past the kill switch's block rules. Today nothing in thinkpol notices it, so the kill switch shows as on while traffic leaks. When this is done, the macOS kill switch reads pf's interface listing at every apply, as the IPv6 guard does, and reports such a skip through its existing "not enforced" path, naming the interfaces. It never edits pf.conf or the main ruleset.

## Scope
1. `KillSwitch.Apply` (macOS) reads `pfctl -s Interfaces -v` (`SkippedNames`) after the anchor is in place and pf is on, the way the guard's `checkBypass` does. Any skipped name but lo0 and the rules' TUN is reported as an Apply error wrapping `ErrKillSwitchInPlace` (the rules are in place, but pf filters none of that interface's packets), with the guard's wording. The agent's keeper turns that into the status it already has: `kill_switch_enforced` false, `apply_failed`, health `kill_switch_not_enforced`, and its warning log with the text.
2. A listing with nothing but lo0 and the TUN skipped is "no skip seen". One with no lo0 line, an empty one included, fails Apply, in place: a Mac's listing always names lo0, so it fails closed. A listing pfctl fails to give is an Apply error, in place, too (no pfctl at all: unsupported).
3. Docs: firewall `doc.go` (the kill switch paragraph saying the listing "isn't read"), `ErrKillSwitchInPlace` and the `KillSwitch` doc comment, RESIDUAL-RISKS.md RR57, and docs/design/security.md's kill switch section.
4. Unit tests with the fake pfctl: `en0 (skip)` reported; lo0's and the utun's skips not; an empty listing and a pfctl failure on the listing Apply errors. Each mutation-checked.

## Out of scope
- Removing someone else's skip, or reloading pf.conf: thinkpol only reports.
- A new error code, state or connect exit code: none is needed (the existing `apply_failed` path is reused).
- Quick passes above the hook, earlier anchors and `nat pass` before the kill switch's anchor (the rest of RR57).
- A skip on a group name (`lo`), which pfctl lists as no interface: whether pf skips the group's members is unmeasured.
- A diag field: `thinkpol diag` already lists every skipped name in the guard's pf check.

## Acceptance
- [x] the macOS kill switch reads the skip listing at every Apply and reports a skip on any interface but lo0 and the TUN, naming it, as an error wrapping `ErrKillSwitchInPlace`
- [x] lo0's and the TUN's skips are not reported; a listing with no lo0 line (an empty one included) or one pfctl refuses fails Apply, in place (fails closed)
- [x] thinkpol edits neither pf.conf nor the main ruleset
- [x] unit tests for each case, each mutation-checked (mutations in the Log)
- [x] docs updated: firewall doc.go, RR57, docs/design/security.md
- [x] `go test ./internal/dataplane/firewall/ ./internal/agent/` on the Mac, `make lint`, `make test`, `GOOS=linux go vet ./...` pass (`make test` on a Mac exits 2, its one failure `lab/labctl`, known: TP-286)
- [ ] device check: with the kill switch on, a skip on a physical interface makes the status say the kill switch isn't enforced, and its log names the interface (proposal in Notes)

## Notes
- **Measured (device run on macOS 26, 2026-11-29).** `set skip on lo0` loaded with /etc/pf.conf is listed by `pfctl -s Interfaces -v` as `lo0 (skip)`, even with pf disabled. A skip on a group's name (`lo`) lists nothing. The earlier belief (TP-048, TP-143) that pfctl never shows `(skip)` was why the kill switch didn't read the listing.

- **Behaviour chosen: the existing "in place, but" path.** `KillSwitch.Apply` ends, once the anchor is in place and pf is on, with `checkSkipped` (killswitch_darwin.go), which reads the listing the guard's `readBypass` reads (`SkippedNames`) and drops lo0 and the rules' TUN as `checkBypass` does. A skip left is an error wrapping `ErrKillSwitchInPlace`, worded as the guard's ("pf skips en0 (`set skip on`), so the kill switch never sees its packets"). The agent's keeper (internal/agent/killswitch.go `keep`, `fail`, `status`) already turns that into `kill_switch_enforced` false, `apply_failed`, health `kill_switch_not_enforced`, its "kill switch not enforced, retrying" warning with the text, and keeps `inPlace` for the stop note. No new code, state or exit code. Every Apply that loads (or finds the anchor intact), enables pf and kills cleanly reads it again (the keeper re-applies on the first loop pass at least 5 s, half its 10 s period, after the last Apply: at worst about 15 s apart), and an Apply that finds the skip gone clears it. A listing pfctl refuses is an Apply error wrapping `ErrKillSwitchInPlace` too (the rules are in place), like the kill switch's other read-backs. With no pfctl the hook check fails first (unsupported), as before.
- **Round 1: a listing without lo0 is unreadable, not "no skip".** The repo's evidence that a Mac's listing names lo0 whether skipped or not: the listing recorded on a Mac (firewall `testdata/pfctl/recorded-interfaces-v.txt`) lists lo0 among its interfaces, unskipped, and the device run above listed `lo0 (skip)`. So `checkSkipped` fails, in place, on a listing with no lo0 line (an empty one included), as on one pfctl refuses.
- **Rounds 1 and 2: the keeper's retry after a pf skip.** checkSkipped alone returns `ErrKillSwitchSkipped` (a skip, a refused listing, one without lo0), which wraps `ErrKillSwitchInPlace`, so every check of the latter reads as before. Only that sentinel holds the keeper (`held`): the same rules are applied again on the first node-loop pass at least every/2 (5 s) after the attempt, at worst about 15 s later, not at every pass (each Apply is about six pfctl runs). The gate is by time, not by tick. Other rules asked are applied at once; any other failure, an in-place one included (a read-back and the state kill that failed after a load pf took), is retried at the next pass, as before round 1. The stop's last apply (runner.shutdown, awaitSection's return) and a toggle (SetKillSwitch, SetAllowLAN) are `due`: they apply, or remove, past the gate. The status stays `apply_failed` in between (no flap), the warning is logged once, and a skip removed is seen within about 15 s, or at once by a toggle.
- **Diag unchanged:** `thinkpol diag` already lists every skipped name in the guard's pf check (`PFReport.Skipped`).
- **Device check (proposal; not written; waits on TP-291, whose pf-skip pre-check refuses every stock Mac today).** A devicetest plan for TP-294, run only while thinkpol is connected with the kill switch on, both before the run starts (so its anchor and reference are in the baseline). The baseline must list no skip: the safety core's pf-skip pre-check refuses to load over one (lab/devicetest/safety/pfskip_darwin.go).
  1. `Read pfctl -s Interfaces -v`: no `(skip)` line at all.
  2. `Do PfSkip("<iface>")` on an interface that is up and has no `default` line in `netstat -rn -f inet` nor in `netstat -rn -f inet6` (macOS keeps a scoped default per interface, and the IPv6 default may be on another interface than IPv4's); prefer one with no global address; never a utun (thinkpol's own TUN is exempt, so a skip on it would read "enforced").
  3. `Read pfctl -s Interfaces -v`: shows `<iface> (skip)`.
  4. `Ask`, answered with Enter alone: if step 3 shows `<iface> (skip)`, wait about 15 s, run `thinkpol status` and `sudo thinkpol logs` in another terminal and leave their output on screen (expected: kill switch not enforced, `apply_failed`; a warning naming the interface; the IPv6 guard reports the same skip, which is expected); if it doesn't, run nothing: the check proves nothing, and step 6 says so.
  5. `UndoLast` (reloads /etc/pf.conf), before any typing, so the skip lasts no longer than the read.
  6. `Ask`: type the status codes step 4 showed (`kill_switch_enforced`, the error code, the health problem), never pasted log text, and whether a warning named the interface; then, after about 15 s, `thinkpol status` again and its codes (expected: enforced). If the connection dropped at any point, say so: the check only counts while connected.
  If the restore isn't CLEAN, do what LEFT lists for each item before anything else; the kill switch's anchor and reference are the agent's, and its next apply loads them again. PfSkip's load and its undo both reload the main ruleset; whether either leaves the anchors under com.apple (the kill switch's, the guard's) in place is unmeasured: if it drops them, the agent's next apply loads them again, and the restore may come out LEFT on the anchor listing rather than CLEAN.
- **Follow-up (next ticket, not filed here):** the guard's `readBypass` (firewall guard_darwin.go, at `SkippedNames`) still reads an empty listing as no skip; the same no-lo0 reasoning applies.
- **Frozen core: allowed without a core change.** The `pf-skip` change takes any name matching `^[a-z][a-z0-9]{0,14}$` (en0 included). Its pre-check needs the main rules, nat and skips equal to the baseline and nothing skipped there; the kill switch changes none of them (its anchor is under com.apple, not in the main listing). Two limits, both inside what the core already allows: `thinkpol status` isn't one of the core's allowed reads (pfctl, scutil, netstat, ifconfig), so the status comes through `Ask` notes; and whether the undo's `pfctl -f /etc/pf.conf` leaves the anchors under com.apple in place is unmeasured (if it drops them, the kill switch's next apply loads its anchor again, and the restore may come out LEFT on the anchor listing rather than CLEAN).

## Log
- 2026-11-30 created in backlog (device run on macOS 26: pfctl lists a skip on an interface's own name; owner approved as M2 work)
- 2026-11-30 backlog → in-progress — owner: agent-tp-294, branch: tp-294-killswitch-skip
- 2026-11-30 implemented: `checkSkipped` in KillSwitch.Apply, fake `noInterfaces`, tests TestKillSwitchReportsASkippedInterface and TestKillSwitchReadsTheSkipsAtEveryApply; docs: firewall doc.go, ErrKillSwitchInPlace, RR57, security.md
- 2026-11-30 mutations, each caught and restored: no checkSkipped call (both tests fail); lo0 not excluded (en0, lo0, lo0+TUN cases fail); TUN not excluded (connected cases fail); an empty listing treated as "can't tell" (empty-listing case fails); a refused listing ignored (refused case fails); a skip not wrapped in ErrKillSwitchInPlace (both tests fail); check only after a load (both tests fail)
- 2026-11-30 checks: go test ./internal/dataplane/firewall/ ok; make lint exit 0; make test exit 2, only lab/labctl failing on a Mac (TP-286, untouched here), firewall and agent ok; GOOS=linux go vet ./... exit 0. No lab run: only a darwin file's code changed (killswitch.go has a comment change only), the rest is docs and darwin tests
- 2026-11-30 not verified: what a real Mac answers for a skip on a physical interface while the kill switch holds (device check in Notes)
- 2026-11-30 in-progress → review — device check open (Notes)
- 2026-11-30 review round 1 (go-paranoid, go-style, pocket-torvalds, Grok), fixes 1–14 applied: the keeper applies the same rules again after an in-place failure only at the re-apply tick (`held`), other failures at every pass as before; a listing without lo0 fails Apply, in place; tests: enable or `-k` failing comes first, the refused state killed and no kill or reload on a repeat, a utun the TUN's name prefixes, the agent's status, health and warning for a skip, the throttle across loop events; docs: firewall doc.go (guard and kill switch paragraphs), ErrKillSwitchInPlace, KillSwitch, RR57, security.md, agent status.go, doc.go and killswitch.go, localapi doc.go, api-overview.md; device-check proposal reworked, depends_on TP-291
- 2026-11-30 round 1 mutations, each caught and restored: `if err == nil` dropped before checkSkipped (TestKillSwitchReadsTheSkipsOnlyAfterEnablingAndKilling fails); checkSkipped moved before the state kill, returning on error (states left: every erroring case fails); killStates set on a skip error (the repeat's kill count fails); strings.HasPrefix for the TUN (the prefix case fails); no lo0 check (the empty-listing case fails); the keeper's throttle removed (TestAKillSwitchInPlaceButFailingIsRetriedAtTheTick fails); an in-place failure reported enforced, and the warning without its error (both new agent tests fail each time). In the earlier mutation line, "check only after a load" was checkSkipped called only when Apply loaded the anchor, and "an empty listing treated as can't tell" is now the behaviour (item 2)
- 2026-11-30 round 1 checks: go test ./internal/dataplane/firewall/ ./internal/agent/ ./internal/agent/localapi/ exit 0; make lint exit 0; GOOS=linux go vet ./... exit 0; make lab-gotest PKG=./internal/agent/... exit 0 (a lab run); make test not rerun this round
- 2026-11-30 round 1 done, back for the delta check; the device check stays open (Notes)
