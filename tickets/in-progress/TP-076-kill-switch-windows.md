---
id: TP-076
title: "Windows: the kill switch"
milestone: M2w
area: dataplane/firewall
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-334]
refs: [D4, docs/design/windows.md#firewall-two-owners-two-sessions, docs/design/windows.md#crash-posture-boot-session-recovery]
needs_human: windows
owner: agent-tp-076
branch: tp-076-windows-kill-switch
---

## Goal
With the kill switch on, nothing leaves a Windows machine while the tunnel is down, a crash included. `diag` shows the firewall's state, so a report from the machine is enough to find a problem.

## Decisions
- The same shapes as on macOS and Linux, on TP-334's firewall code. The part that blocks outlives a crash; the part that lets traffic through dies with the agent.
- Between power-on and the agent's start nothing is blocked (decision 10, RR77).

## Won't handle
- Forwarded traffic (a hotspot, ICS): built, unproven, since the owner's machine doesn't forward (decision 17, RR88).
- Hyper-V guests and WSL2: unproven (RR79).

## Done when
On the owner's machine, with the kill switch on: killing the agent or the server cuts everything but the entries (and the LAN with allow-LAN) until the tunnel is back; `disconnect` with the switch off frees the network; `diag` works connected, and after a crash.

## Notes
- Includes the diag readers for the firewall and the service (was TP-335).
- The older texts: `git show 76976bfb:tickets/backlog/TP-076-kill-switch-windows.md`, `git show 76976bfb:tickets/backlog/TP-335-windows-diag-readers-device-checklist.md`. Where they differ, this ticket wins.

## Log
- 2026-10-15 created in backlog
- 2026-10-15 docs: board fix-ups (log order, refs, parked notes)
- 2026-12-12 docs: milestone M2w (owner, 2026-12-12); depends on W9 once filed, not on TP-047
- 2026-12-12 docs: depends_on TP-047 as the blocker until W9 is filed (TP-048 alone is done and read as startable)
- 2026-12-12 docs: updated to W10's row of windows.md r7 (approved); depends on TP-334 (W9)
- 2026-12-23 rewritten as one feature; absorbs TP-335
- 2026-12-23 backlog → in-progress — owner: agent-tp-076, branch: tp-076-windows-kill-switch
