---
id: TP-326
title: "Windows: the groundwork, and a probe of what the owner's machine allows"
milestone: M2w
area: build
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-313]
refs: [docs/design/windows.md#files-and-paths, docs/design/windows.md#crash-posture-boot-session-recovery, docs/design/windows.md#the-owners-machine]
needs_human: windows
owner: agent-tp-326
branch: tp-326-windows-groundwork-and-probe
---

## Goal
The two things every other Windows ticket stands on. `thinkpol.exe` builds with Wintun inside, and it can tell a directory only administrators can write from one anyone can, and one boot from the next. And one program the owner runs once shows which parts of the firewall design work on their machine, so tunnel mode and the kill switch are built on facts.

## Decisions
- The design is [windows.md](../../docs/design/windows.md) (r7, approved by the owner, 2026-12-12). Windows 11, x64, unsigned, no CI machines and no VMs: the owner's machine is the only real test.
- `wintun.dll` is fetched by a pinned hash, embedded behind a build tag, checked and rewritten at start (decision 12).

## Won't handle
- What that machine doesn't have: forwarding, native IPv6, WSL2, Docker. Their rows in RESIDUAL-RISKS.md say "unproven".

## Done when
`make build-windows` makes a `thinkpol.exe`, and `make lint` covers the Windows files. The owner runs the probe in an elevated terminal: one command, a few minutes, no lasting change to the machine, and one text file at the end that answers every question tunnel mode and the kill switch depend on.

## Notes
- The older texts, with the full list of questions and what to do when an answer is no (plan B): `git show 76976bfb:tickets/backlog/TP-047-windows-dataplane.md`, `git show 76976bfb:tickets/backlog/TP-326-windows-build-harness-a0-probe.md`. Where they differ, this ticket wins.

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
- 2026-12-13 docs: depends on TP-318 (owner, 2026-12-13: Windows after the configuration revision)
- 2026-12-23 rewritten as one feature; the epic TP-047 is gone, its probe list and plan B stay in history
- 2026-12-23 backlog → in-progress — owner: agent-tp-326, branch: tp-326-windows-groundwork-and-probe
