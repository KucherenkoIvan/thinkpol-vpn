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
- [ ] the macOS kill switch reads the skip listing at every Apply and reports a skip on any interface but lo0 and the TUN, naming it, as an error wrapping `ErrKillSwitchInPlace`
- [ ] lo0's and the TUN's skips, and an empty listing, are not reported; a failed listing is an Apply error as other pfctl reads are
- [ ] thinkpol edits neither pf.conf nor the main ruleset
- [ ] unit tests for each case, each mutation-checked (mutations in the Log)
- [ ] docs updated: firewall doc.go, RR57, docs/design/security.md
- [ ] `go test ./internal/dataplane/firewall/ ./internal/agent/` on the Mac, `make lint`, `make test`, `GOOS=linux go vet ./...` pass
- [ ] device check: with the kill switch on, a skip on a physical interface makes the status say the kill switch isn't enforced, and its log names the interface (proposal in Notes)

## Notes
- **Measured (device run on macOS 26, 2026-11-29).** `set skip on lo0` loaded with /etc/pf.conf is listed by `pfctl -s Interfaces -v` as `lo0 (skip)`, even with pf disabled. A skip on a group's name (`lo`) lists nothing. The earlier belief (TP-048, TP-143) that pfctl never shows `(skip)` was why the kill switch didn't read the listing.

## Log
- 2026-11-30 created in backlog (device run on macOS 26: pfctl lists a skip on an interface's own name; owner approved as M2 work)
- 2026-11-30 backlog → in-progress — owner: agent-tp-294, branch: tp-294-killswitch-skip
