---
id: TP-330
title: "Windows: the commands work from an ordinary terminal"
milestone: M2w
area: agent/localapi
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-313]
refs: [docs/design/windows.md#local-api-over-a-named-pipe, docs/design/desktop-client.md#the-local-api]
needs_human: windows
owner: agent-tp-330
branch: tp-330-windows-local-api
---

## Goal
On Windows a member runs `thinkpol status`, `connect`, `disconnect` and the settings commands without administrator rights, and nobody outside the group can.

## Decisions
- A named pipe under `ProtectedPrefix\Administrators`, served by go-winio; the server reads the caller from the pipe, the client checks that the server is SYSTEM or an administrator.
- Members are the local group `thinkpol`; administrators may do everything. The same rules decide on every OS.

## Won't handle
- A member added to the group while logged in: it counts from the next logon (RR43, as on Linux).

## Done when
The rules who may do what are one piece of code tested on every OS. On the owner's machine: status, connect, disconnect and a setting from an unelevated terminal of a member; `logs` only from an elevated one; an account outside the group is refused.

## Notes
- The machine's own test waits for TP-331, which makes the group and runs the agent as a service.
- The older text: `git show 76976bfb:tickets/backlog/TP-330-windows-local-api-over-a-named-pipe-the-thinkpol-group.md`. Where they differ, this ticket wins.

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
- 2026-12-23 rewritten as one feature; no longer waits for TP-328: the pipe and the rules stand on their own
- 2026-12-23 backlog → in-progress — owner: agent-tp-330, branch: tp-330-windows-local-api
