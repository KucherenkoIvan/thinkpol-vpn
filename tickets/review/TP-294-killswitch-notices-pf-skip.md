---
id: TP-294
title: "macOS kill switch: notice a pf skip on any interface but lo0 and its utun"
milestone: M2
area: dataplane/firewall
stream: core
repo: thinkpol-vpn
size: S
depends_on: []
refs: [D4, R2, RR57]
needs_human: macos
owner: "agent-tp-294"
branch: "tp-294-killswitch-skip"
---

## Goal
A pf skip on any interface but lo0 and the kill switch's utun (`set skip on en0`, from any tool or pf.conf) makes pf pass that interface's traffic past the kill switch's block rules. Today nothing in thinkpol notices it, so the kill switch shows as on while traffic leaks. When this is done, the macOS kill switch reads pf's interface listing at every apply, as the IPv6 guard does, and reports such a skip through its existing "not enforced" path, naming the interfaces. It never edits pf.conf or the main ruleset.

## Scope
1. `KillSwitch.Apply` (macOS) reads `pfctl -s Interfaces -v` (`SkippedNames`) after the anchor is in place and pf is on, the way the guard's `checkBypass` does. Any skipped name but lo0 and the rules' TUN is reported as an Apply error wrapping `ErrKillSwitchInPlace` (the rules are in place, but pf filters none of that interface's packets), with the guard's wording. The agent's keeper turns that into the status it already has: `kill_switch_enforced` false, `apply_failed`, health `kill_switch_not_enforced`, and its warning log with the text.
2. An empty listing, or one with only lo0 and the TUN skipped, is "no skip seen". A listing pfctl fails to give is handled like any other pfctl read the kill switch makes: an Apply error (no pfctl at all: unsupported).
3. Docs: firewall `doc.go` (the kill switch paragraph saying the listing "isn't read"), `ErrKillSwitchInPlace` and the `KillSwitch` doc comment, RESIDUAL-RISKS.md RR57, and docs/design/security.md's kill switch section.
4. Unit tests with the fake pfctl: `en0 (skip)` reported; lo0's and the utun's skips not; an empty listing not; a pfctl failure on the listing an ordinary Apply error. Each mutation-checked.

## Out of scope
- Removing someone else's skip, or reloading pf.conf: thinkpol only reports.
- A new error code, state or connect exit code: none is needed (the existing `apply_failed` path is reused).
- Quick passes above the hook, earlier anchors and `nat pass` before the kill switch's anchor (the rest of RR57).
- A skip on a group name (`lo`), which pfctl lists as no interface: whether pf skips the group's members is unmeasured.
- A diag field: `thinkpol diag` already lists every skipped name in the guard's pf check.

## Acceptance
- [x] the macOS kill switch reads the skip listing at every Apply and reports a skip on any interface but lo0 and the TUN, naming it, as an error wrapping `ErrKillSwitchInPlace`
- [x] lo0's and the TUN's skips, and an empty listing, are not reported; a failed listing is an Apply error as other pfctl reads are
- [x] thinkpol edits neither pf.conf nor the main ruleset
- [x] unit tests for each case, each mutation-checked (mutations in the Log)
- [x] docs updated: firewall doc.go, RR57, docs/design/security.md
- [x] `go test ./internal/dataplane/firewall/ ./internal/agent/` on the Mac, `make lint`, `make test`, `GOOS=linux go vet ./...` pass (`make test` on a Mac but `lab/labctl`, TP-286)
- [ ] device check: with the kill switch on, a skip on a physical interface makes the status say the kill switch isn't enforced, and its log names the interface (proposal in Notes)

## Notes
- **Measured (device run on macOS 26, 2026-11-29).** `set skip on lo0` loaded with /etc/pf.conf is listed by `pfctl -s Interfaces -v` as `lo0 (skip)`, even with pf disabled. A skip on a group's name (`lo`) lists nothing. The earlier belief (TP-048, TP-143) that pfctl never shows `(skip)` was why the kill switch didn't read the listing.

- **Behaviour chosen: the existing "in place, but" path.** `KillSwitch.Apply` ends, once the anchor is in place and pf is on, with `checkSkipped` (killswitch_darwin.go), which reads the listing the guard's `readBypass` reads (`SkippedNames`) and drops lo0 and the rules' TUN as `checkBypass` does. A skip left is an error wrapping `ErrKillSwitchInPlace`, worded as the guard's ("pf skips en0 (`set skip on`), so the kill switch never sees its packets"). The agent's keeper (internal/agent/killswitch.go `keep`, `fail`, `status`) already turns that into `kill_switch_enforced` false, `apply_failed`, health `kill_switch_not_enforced`, its "kill switch not enforced, retrying" warning with the text, and keeps `inPlace` for the stop note. No new code, state or exit code. Every Apply reads it again (the keeper re-applies every 10 s, the guard's poll period too), and an Apply that finds the skip gone clears it. A listing pfctl refuses is an Apply error wrapping `ErrKillSwitchInPlace` too (the rules are in place), like the kill switch's other read-backs. With no pfctl the hook check fails first (unsupported), as before.
- **Diag unchanged:** `thinkpol diag` already lists every skipped name in the guard's pf check (`PFReport.Skipped`).
- **Device check (proposal; not written).** The smallest check is a devicetest plan for TP-294, run with thinkpol connected and the kill switch on before the run starts (so its anchor and reference are in the baseline):
  1. `Read pfctl -s Interfaces -v` (no skip but lo0's, if any);
  2. `Do PfSkip("<the Mac's physical interface>")`, e.g. en0;
  3. `Read pfctl -s Interfaces -v` (shows `<iface> (skip)`);
  4. `Ask`: wait about 15 s, run `thinkpol status`, type what `kill_switch` says (expected: enforced false, `apply_failed`) and whether the agent's log warns naming the interface;
  5. `UndoLast` (reloads /etc/pf.conf);
  6. `Ask`: after about 15 s `thinkpol status` again (expected: enforced true).
  Traffic on that interface passes the kill switch between steps 2 and 5: that is what the step tests, so keep it short.
- **Frozen core: allowed without a core change.** The `pf-skip` change takes any name matching `^[a-z][a-z0-9]{0,14}$` (en0 included). Its pre-check needs the main rules, nat and skips equal to the baseline and nothing skipped there; the kill switch changes none of them (its anchor is under com.apple, not in the main listing). Two limits, both inside what the core already allows: `thinkpol status` isn't one of the core's allowed reads (pfctl, scutil, netstat, ifconfig), so the status comes through `Ask` notes; and whether the undo's `pfctl -f /etc/pf.conf` leaves the anchors under com.apple in place is unmeasured (if it drops them, the kill switch's next apply loads its anchor again, and the restore may come out LEFT on the anchor listing rather than CLEAN).

## Log
- 2026-11-30 created in backlog (device run on macOS 26: pfctl lists a skip on an interface's own name; owner approved as M2 work)
- 2026-11-30 backlog → in-progress — owner: agent-tp-294, branch: tp-294-killswitch-skip
- 2026-11-30 implemented: `checkSkipped` in KillSwitch.Apply, fake `noInterfaces`, tests TestKillSwitchReportsASkippedInterface and TestKillSwitchReadsTheSkipsAtEveryApply; docs: firewall doc.go, ErrKillSwitchInPlace, RR57, security.md
- 2026-11-30 mutations, each caught and restored: no checkSkipped call (both tests fail); lo0 not excluded (en0, lo0, lo0+TUN cases fail); TUN not excluded (connected cases fail); an empty listing treated as "can't tell" (empty-listing case fails); a refused listing ignored (refused case fails); a skip not wrapped in ErrKillSwitchInPlace (both tests fail); check only after a load (both tests fail)
- 2026-11-30 checks: go test ./internal/dataplane/firewall/ ok; make lint exit 0; make test exit 2, only lab/labctl failing on a Mac (TP-286, untouched here), firewall and agent ok; GOOS=linux go vet ./... exit 0. No lab run: only a darwin file's code changed (killswitch.go has a comment change only), the rest is docs and darwin tests
- 2026-11-30 not verified: what a real Mac answers for a skip on a physical interface while the kill switch holds (device check in Notes)
- 2026-11-30 in-progress → review — device check open (Notes)
