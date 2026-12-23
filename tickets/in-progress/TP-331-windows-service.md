---
id: TP-331
title: "Windows: runs as a service, updates and rolls back"
milestone: M2w
area: agent/service
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-330]
refs: [docs/design/windows.md#service, docs/design/windows.md#recovery]
needs_human: windows
owner: agent-tp-331
branch: tp-331-windows-service
---

## Goal
On Windows thinkpol installs with one command, starts with the machine, comes back after a crash, updates and goes back like on macOS and Linux. From here the owner can use it daily in mode `network`.

## Decisions
- `sc.exe` as LocalSystem, compared with the canonical definition like the systemd unit. Restart after 5 s without a limit.
- Update keeps master's steps and adds one: the running file is moved aside first, since Windows can't replace it (decision 19: no new rollback options).

## Won't handle
- An agent that dies at every start is restarted for ever; recovery disables the service first (RR87).
- After "Shut down" with Fast Startup the agent resumes instead of starting, so connect-on-boot doesn't act: it is as it was left.

## Done when
On the owner's machine: install, a restart with connect-on-boot, a killed agent that comes back, an update, a bad update that goes back by itself, `rollback`, `diag` with the agent stopped, uninstall.

## Notes
- The older texts: `git show 76976bfb:tickets/backlog/TP-331-windows-the-windows-service.md`, `git show 76976bfb:tickets/backlog/TP-332-windows-service-update-rollback-crash-trace.md`. Where they differ, this ticket wins.
- The owner's session for this ticket also runs the local API's check: [TP-330](../done/TP-330-windows-local-api.md), "Check on Windows".

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
- 2026-12-23 rewritten as one feature; absorbs TP-332
- 2026-12-23 backlog → in-progress — owner: agent-tp-331, branch: tp-331-windows-service; built beside TP-328, the owner tries it after the first reach
