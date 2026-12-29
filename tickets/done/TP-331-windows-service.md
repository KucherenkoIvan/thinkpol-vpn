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
- An update killed in the instant between its two renames leaves no installed binary: the agent runs on until it stops, then doesn't start; `"%ProgramFiles%\thinkpol\thinkpol.previous.exe" service install` puts it right, and the next update says so.
- An install within 5 s of the agent's death may meet Windows' own restart of it and stop with an error (an agent runs, or the crash trace is in use): the service runs, and a second install works.
- Any user of the machine who holds the update's journal open keeps updates out, as "another update runs": nothing is lost.
- An uninstall run by the installed binary leaves that file, renamed, until the next restart.
- After "Shut down" with Fast Startup the agent resumes instead of starting, so connect-on-boot doesn't act: it is as it was left.

## Done when
On the owner's machine: install, a restart with connect-on-boot, a killed agent that comes back, an update, a bad update that goes back by itself, `rollback`, `diag` with the agent stopped, uninstall.

## Notes
- The older texts: `git show 76976bfb:tickets/backlog/TP-331-windows-the-windows-service.md`, `git show 76976bfb:tickets/backlog/TP-332-windows-service-update-rollback-crash-trace.md`. Where they differ, this ticket wins.
- How it works: [`service`](../../internal/agent/service/doc.go), "Windows". What the design asked for and isn't built: [windows.md](../../docs/design/windows.md#service).

### Check on Windows, about 30 minutes, mostly waiting
After [the first reach](../../docs/design/windows.md#the-first-reach), so the node has its keys and map. It also checks the local API (TP-330).

**A** is PowerShell run as administrator (Windows PowerShell 5.1, `powershell.exe`), **M** an ordinary PowerShell of the same user. In each new window first:
```powershell
Set-Alias thinkpol "$env:ProgramFiles\thinkpol\thinkpol.exe"
```

0. On the development machine, three builds: two good ones, and one whose agent dies as it starts.
   ```sh
   make build-windows VERSION=one && cp bin/thinkpol.exe one.exe
   make build-windows VERSION=two && cp bin/thinkpol.exe two.exe
   perl -pi -e 's/e\.stderr = stderr$/panic("a bad build")/' cmd/thinkpol/main.go
   make build-windows VERSION=bad && cp bin/thinkpol.exe bad.exe
   git checkout cmd/thinkpol/main.go
   ```
   Copy the three to one folder on the Windows machine and `cd` to it in A. Stop an `up` that still runs in a terminal.
1. **Install.** A:
   ```powershell
   .\one.exe service install -mode network
   sc.exe qc thinkpol; sc.exe qfailure thinkpol
   icacls "$env:ProgramFiles\thinkpol"
   ```
   Expect "installed and started"; then `AUTO_START`, `LocalSystem`, the path in quotes; a restart after 5000 ms; full rights for SYSTEM and Administrators alone, read and execute for Users. `-mode` is ignored if the first reach left a `config.json`. Sign out and in again: the group counts from then. A sign-out must not touch the agent: `Get-Process thinkpol | Select-Object Id` in A gives the same number before and after.
2. **The commands from an ordinary terminal.** M:
   ```powershell
   whoami /groups | findstr thinkpol
   foreach ($c in 'status','disconnect','connect','connect-on-boot','logs') { thinkpol $c; "$c exit $LASTEXITCODE" }
   ```
   Expect the group listed and exit 0 for all but `logs`, which says "permission denied" and exits 77.
3. **The pipe's rights.** A:
   ```powershell
   thinkpol logs; "exit $LASTEXITCODE"
   $open = { $p = New-Object IO.Pipes.NamedPipeClientStream('.', 'ProtectedPrefix\Administrators\thinkpol\api', [IO.Pipes.PipeAccessRights]::FullControl, [IO.Pipes.PipeOptions]::None, [Security.Principal.TokenImpersonationLevel]::Identification, [IO.HandleInheritability]::None); $p.Connect(5000); $p }
   $a = & $open; $b = & $open
   $a.GetAccessControl().Sddl; $b.GetAccessControl().Sddl
   $a.Dispose(); $b.Dispose()
   ```
   Expect the log and exit 0, then the same line twice: owner `O:BA`, `D:P`, full rights for `SY` and `BA`, `0x120083` for the group's SID, no one else. M: `New-Object IO.Pipes.NamedPipeServerStream('ProtectedPrefix\Administrators\thinkpol\other')` says "Access to the path is denied".
4. **An account outside the group.** A:
   ```powershell
   net user tp-outsider * /add
   runas /user:tp-outsider powershell
   ```
   In the window that opens: `& "$env:ProgramFiles\thinkpol\thinkpol.exe" status; $LASTEXITCODE`. Expect "permission denied" and 77. Then `sc.exe control thinkpol 128`: access denied, 5 (it would stop the agent for good). Close it. Undo, A:
   ```powershell
   Get-CimInstance Win32_UserProfile | Where-Object LocalPath -like '*\tp-outsider' | Remove-CimInstance
   net user tp-outsider /delete
   ```
5. **A killed and a stopped agent.** M: `thinkpol connect`. A: `taskkill /F /IM thinkpol.exe`, wait 10 s. M: `thinkpol status`: connected again. The same after `sc.exe stop thinkpol` in A: Windows starts it again by itself.
6. **A restart.** M: `thinkpol connect-on-boot on`. Start → Power → **Restart** (not "Shut down"). M: `thinkpol status`: connected, without having been started. Then `thinkpol connect-on-boot off`, unless you want it on.
7. **An update, and going back.** A:
   ```powershell
   thinkpol service update .\two.exe
   thinkpol status | findstr version
   thinkpol service update -rollback
   thinkpol status | findstr version
   dir -Force "$env:ProgramFiles\thinkpol"
   ```
   Expect no warning about the definition, "update done" and version two, "rollback done" and version one, connected throughout but for seconds; in the directory `thinkpol.exe`, `thinkpol.previous.exe`, `wintun.dll`, `.thinkpol.update.lock`, and perhaps one `.thinkpol.displaced-…exe` (the program that ran the command; the next install or update removes it).
8. **A bad update.** A: `thinkpol service update .\bad.exe; "exit $LASTEXITCODE"`. While it waits (a minute), a second A: `Get-Content "$env:ProgramData\thinkpol\crash-trace"`: "a bad build" and the panic's lines, once per start. Then the first says it rolled back, exit 1; `thinkpol status` shows version one, connected.
9. **`diag` with the agent stopped.** A plain `sc.exe stop` comes back after 5 s, so disable it first. A:
   ```powershell
   sc.exe config thinkpol start= disabled
   sc.exe stop thinkpol
   Start-Sleep 10
   thinkpol diag; "exit $LASTEXITCODE"
   ```
   Expect a snapshot with `not_running` and exit 0. M: `thinkpol status; $LASTEXITCODE`: "the thinkpol service is not running", 69; `thinkpol diag; $LASTEXITCODE`: 77, saying to run it elevated. Undo, A: `sc.exe config thinkpol start= auto; sc.exe start thinkpol`; M: `thinkpol status` answers.
10. **Uninstall.** Close `services.msc` if it is open (it keeps a removed service listed). A:
    ```powershell
    .\one.exe service uninstall
    ```
    Nothing is left:
    ```powershell
    sc.exe query thinkpol
    Get-Process thinkpol -ErrorAction SilentlyContinue
    Test-Path "$env:ProgramFiles\thinkpol"
    Get-DnsClientNrptRule
    dir -Force "$env:ProgramData\thinkpol"
    ```
    Expect error 1060, nothing, `False`, no rule for the space, and the node's own files alone (`config.json`, `space`, `preferences.pb`, the cache), no `run`. The group and the Wintun driver stay; `net localgroup thinkpol /delete` removes the group. To go on using it, run step 1 again.

If something goes wrong halfway: `.\one.exe service install` puts the service right whatever state it is in, and [recovery](../../docs/design/windows.md#recovery) stops an agent that dies at every start.

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
- 2026-12-23 rewritten as one feature; absorbs TP-332
- 2026-12-23 backlog → in-progress — owner: agent-tp-331, branch: tp-331-windows-service; built beside TP-328, the owner tries it after the first reach
- 2026-12-23 in-progress → review — built; both reviews answered (one hole closed: any user could stop the agent for good). Not verified: no Windows code has run, only compiled, read against the documentation and the library sources, and its deciding parts tested against a fake; the check in Notes is for the owner's machine
- 2026-12-23 merged to `master`; stays in review until the owner's session on Windows (Notes)
- 2026-12-23 on a real Windows 11 PC: install works, and a killed agent is back after 5 s, connected. Left: the update and the bad update, a restart with connect-on-boot, the account outside the group, uninstall.
- 2026-12-29 review → done — the rest on the owner's Windows 11 PC: connected 23 s after a restart with nobody signed in; an update and back by hand; a bad update that went back by itself (exit 1); an account outside the group refused everywhere; `diag` and `status` with the service stopped; uninstall left the group, the keys and the settings, and an install after it connected at once
