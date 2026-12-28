---
id: TP-431
title: "Firewall rules the kernel refused are reported as refused"
milestone: M5
area: dataplane/firewall
stream: core
repo: thinkpol-vpn
size: S
depends_on: [TP-413, TP-426]
refs: []
owner: agent-firewall
branch: tp-431-refused-rules
---

## Goal
`Flush` of the nftables library (v0.3.0) can return no error although the kernel refused the whole batch. TP-413's author saw it on a kernel without the module one rule needed: no error and no table. The kill switch, the IPv6 guard and the supervisor's tables take that for success, so the status can say "in place" with nothing there.

## Decisions
- A newer version of the library reports the refusal by itself, so taking that version is the fix, and nothing is read back. A refusal goes the way a refused rule goes today.

## Won't handle
- Working without the missing module: the machine's owner gets the error.
- A process with 1024 or more files open: the library's `Flush` would panic there (it waits with `pselect`; its pull request 352), so writing or reading rules is an error until files are closed. As at any failed renewal, the tables in place stay and the status says that the kill switch or the guard isn't enforced; the kill switch's direct destinations expire after 30 s, and a member's gate ends and is started again until its rules go in. What that can let out: RR114.

## Done when
With a rule the kernel refuses in silence, turning the kill switch on ends in an error, the status doesn't say it is in place, and the same holds for the guard and the supervisor's tables; a test shows it for each place that writes rules.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-firewall, branch: tp-431-refused-rules
- 2026-12-28 The library's `master` reads every answer, so its pinned commit is the fix and nothing is read back; `PassUsers` no longer does either. The library has no release with it yet.
- 2026-12-28 in-progress → review — one review by two reviewers, answered. Lint, unit tests, the full lab and the two packages' lab tests pass. Not tried: a kernel that really lacks a module; the tests ask any kernel for a chain type that none has.
- 2026-12-28 review → done — merged
