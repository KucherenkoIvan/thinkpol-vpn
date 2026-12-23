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
- A program that keeps a dead agent's connection open keeps the pipe's name taken: the next agent runs without the API, retrying every 10 s, until that program lets go. Only members and administrators can connect at all.
- With all 32 connections in use, a command gives up after 5 s (exit 1) instead of waiting as on Linux and macOS.

## Done when
The rules who may do what are one piece of code tested on every OS. On the owner's machine: status, connect, disconnect and a setting from an unelevated terminal of a member; `logs` only from an elevated one; an account outside the group is refused.

## Notes
- The machine's own test waits for TP-331, which makes the group and runs the agent as a service.
- The older text: `git show 76976bfb:tickets/backlog/TP-330-windows-local-api-over-a-named-pipe-the-thinkpol-group.md`. Where they differ, this ticket wins.

- **Every instance has the same rights with go-winio as it is.** v0.6.2 passes the descriptor for the first instance only, which is right: Windows keeps it for the pipe and checks every later instance and client against it. Sources: Microsoft's "Named Pipe Security and Access Rights" (creating an instance of an existing pipe is checked against that pipe's DACL), ReactOS's npfs `create.c` (`SeAssignSecurity` only in `NpCreateNewNamedPipe`, kept on the pipe), Tailscale's `safesocket/pipe_windows.go`. Step 2 below checks it.
- The owner is always Administrators: SYSTEM may set it too, so the client needs one check.

### Check on Windows, after TP-331's install
Worked into [TP-331](../review/TP-331-windows-service.md)'s steps: run those. Step 5 below no longer keeps the agent stopped: a plain `sc.exe stop` is a restart.

`thinkpol` is the installed binary's path. The group has the owner's account in it, and that account has logged on again since.

1. The member's ordinary PowerShell:
   ```powershell
   whoami /groups | findstr thinkpol
   foreach ($c in 'status','disconnect','connect','connect-on-boot','logs') { thinkpol $c; "$c exit $LASTEXITCODE" }
   thinkpol connect-on-boot off; "set off exit $LASTEXITCODE"
   thinkpol connect-on-boot on; "set on exit $LASTEXITCODE"
   ```
   Expect the group listed, exit 0 for all but `logs`, which says "permission denied" and exits 77. Leave connect-on-boot as it was before.
2. Elevated Windows PowerShell 5.1 (`powershell.exe`, not `pwsh`):
   ```powershell
   thinkpol logs; "exit $LASTEXITCODE"
   $open = { $p = New-Object IO.Pipes.NamedPipeClientStream('.', 'ProtectedPrefix\Administrators\thinkpol\api', [IO.Pipes.PipeAccessRights]::FullControl, [IO.Pipes.PipeOptions]::None, [Security.Principal.TokenImpersonationLevel]::Identification, [IO.HandleInheritability]::None); $p.Connect(5000); $p }
   $a = & $open; $b = & $open
   $a.GetAccessControl().Sddl; $b.GetAccessControl().Sddl
   $a.Dispose(); $b.Dispose()
   ```
   Expect the log and exit 0, then the same line twice: owner `O:BA`, `D:P`, full rights for `SY` and `BA`, `0x120083` for the group's SID, no one else.
3. The member's ordinary PowerShell: `New-Object IO.Pipes.NamedPipeServerStream('ProtectedPrefix\Administrators\thinkpol\other')`. Expect "Access to the path is denied".
4. An account outside the group. Elevated PowerShell:
   ```powershell
   net user tp-outsider * /add
   runas /user:tp-outsider powershell
   ```
   In the window that opens: `thinkpol status; $LASTEXITCODE`. Expect "permission denied" and 77.
5. The agent stopped. Elevated: `sc.exe stop thinkpol`. The member's ordinary PowerShell: `thinkpol status; $LASTEXITCODE`. Expect "the thinkpol service is not running" and 69. Elevated: `sc.exe start thinkpol`; `status` answers again.
6. Undo, elevated PowerShell:
   ```powershell
   Get-CimInstance Win32_UserProfile | Where-Object LocalPath -like '*\tp-outsider' | Remove-CimInstance
   net user tp-outsider /delete
   ```

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
- 2026-12-23 rewritten as one feature; no longer waits for TP-328: the pipe and the rules stand on their own
- 2026-12-23 backlog → in-progress — owner: agent-tp-330, branch: tp-330-windows-local-api
- 2026-12-23 in-progress → review — built; both reviews answered. Not verified: no Windows code has run, only compiled and read against the documentation and go-winio's source; the check above is for the owner's machine
- 2026-12-23 review → done — merged; no Windows code has run yet: the check in Notes is part of the session after TP-331
