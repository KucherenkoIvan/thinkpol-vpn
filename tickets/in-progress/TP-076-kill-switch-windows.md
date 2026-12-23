---
id: TP-076
title: "Windows: the kill switch"
milestone: M2w
area: dataplane/firewall
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-334]
refs: [D4, docs/design/windows.md#firewall-two-owners, docs/design/windows.md#crash-posture-boot-session-recovery]
needs_human: windows
owner: agent-tp-076
branch: tp-076-windows-kill-switch
---

## Goal
With the kill switch on, nothing leaves a Windows machine while the tunnel is down, a crash included. `diag` shows the firewall's state, so a report from the machine is enough to find a problem.

## Decisions
- The same shapes as on macOS and Linux, on TP-334's firewall code. One set of filters that outlives a crash whole: as on macOS, the direct destinations stay reachable until the next start (RR18).
- Between power-on and the agent's start nothing is blocked (decision 10, RR77).

## Won't handle
- Linux's 30-second expiry of the direct destinations after a crash: it takes a second firewall session that dies with the agent.
- Forwarded traffic (a hotspot, ICS): built, unproven, since the owner's machine doesn't forward (decision 17, RR88).
- Hyper-V guests and WSL2: unproven (RR79).

## Done when
On the owner's machine, with the kill switch on: killing the agent or the server cuts everything but the entries (and the LAN with allow-LAN) until the tunnel is back; `disconnect` with the switch off frees the network; `diag` works connected, and after a crash.

## Notes
- Includes the diag readers for the firewall and the service (was TP-335).
- The older texts: `git show 76976bfb:tickets/backlog/TP-076-kill-switch-windows.md`, `git show 76976bfb:tickets/backlog/TP-335-windows-diag-readers-device-checklist.md`. Where they differ, this ticket wins.
- How it works: [`firewall`](../../internal/dataplane/firewall/doc.go) "The kill switch".

### The session on Windows, about 15 minutes

Every block is **PowerShell run as administrator** (Windows PowerShell 5.1), over ssh from a machine on the same LAN. The kill switch cuts ssh too, so allow-LAN stays on but in step 6, which runs by itself and undoes itself. Other VPN programs' tunnels are off. If ssh is lost, wait: step 6 gives it back after a minute or two, step 0 after 40.

Names: `<public-ip>` is an address on the internet that answers over HTTP and that no rule sends direct, `<big-file>` a download of 100 MB or more over `http://` from an address (not a name), `<router>` the LAN router's address, `<entry>:<port>` a server's address and its `reality` port, `<entries>` all the servers' addresses with commas between, `<id>` the real adapter's Id in `pktmon list`.

0. **A way back**, in case the PC can't be reached: in 40 minutes Windows takes thinkpol down by itself.
   ```powershell
   $do = New-ScheduledTaskAction -Execute cmd.exe -Argument '/c sc.exe config thinkpol start= disabled & taskkill /F /IM thinkpol.exe & ping -n 4 127.0.0.1 >nul & "%ProgramFiles%\thinkpol\thinkpol.exe" rollback'
   Register-ScheduledTask thinkpol-session -Action $do -Trigger (New-ScheduledTaskTrigger -Once -At (Get-Date).AddMinutes(40)) -User SYSTEM -RunLevel Highest -Force
   mkdir C:\tp076 -Force | Out-Null; cd C:\tp076
   Set-Alias thinkpol "$env:ProgramFiles\thinkpol\thinkpol.exe"
   ```
   What each step asks is one file, `C:\tp076\probe.ps1`. Fill in the names, and dot-source it in every new window or connection, after the last two lines above:
   ```powershell
   @'
   $page = '<public-ip>'; $router = '<router>'; $entry = '<entry>:<port>'; $file = '<big-file>'; $nic = '<id>'
   function probe {
     Clear-DnsClientCache
     "page    " + (curl.exe -s -m 5 -o NUL -w "%{http_code}" "http://$page/")
     "page 6  " + (curl.exe -s -m 5 -o NUL -w "%{http_code}" "http://[2001:db8::1]/")
     "lookup  " + [bool](Resolve-DnsName example.net -Type A -DnsOnly -QuickTimeout -ErrorAction SilentlyContinue)
     "router's lookup " + [bool](Resolve-DnsName example.net -Type A -Server $router -QuickTimeout -ErrorAction SilentlyContinue)
     "ping    " + (Test-Connection $page -Count 1 -Quiet)
     "LAN     " + (Test-Connection $router -Count 1 -Quiet)
     "entry   " + (curl.exe -s -m 5 -o NUL -w "%{time_connect}" "http://$entry/")
   }
   # Ends by itself 10 seconds after nothing more arrives, or after 60.
   $download = { param($u) curl.exe -s -m 60 --limit-rate 20k --speed-limit 1 --speed-time 10 -o NUL -w "download: %{size_download} bytes in %{time_total} s" $u }
   function wire($name) {
     pktmon etl2txt "$name.etl" --out "$name.txt" | Out-Null; pktmon etl2pcap "$name.etl" --out "$name.pcapng" | Out-Null
     Select-String "$name.txt" -Pattern '(\S+) > (\S+?): ' | ForEach-Object { $_.Matches[0].Groups[1].Value + ' > ' + $_.Matches[0].Groups[2].Value } | Group-Object | Sort-Object Count -Descending | Select-Object Count, Name
   }
   '@ | Set-Content probe.ps1
   . .\probe.ps1
   ```
1. **The program, connected.** `make build-windows` on the development machine, `bin/thinkpol.exe` into `C:\tp076`. `config.json` says `"mode": "tunnel"` ([TP-334](../review/TP-334-windows-tunnel-mode.md), step 1).
   ```powershell
   Unblock-File .\thinkpol.exe
   .\thinkpol.exe service install
   thinkpol allow-lan on
   thinkpol split-tunnel off
   thinkpol connect; Start-Sleep 10
   thinkpol status
   thinkpol kill-switch on
   thinkpol status; probe
   thinkpol diag > diag-connected.txt
   ```
   Expect `health: ok` both times (no `kill_switch_unsupported`), a page's code, `000` for `page 6`, True for the lookup, the ping and the LAN, **False for the router's lookup**, and an entry time above 0. A failure names a Windows call and a number: copy it. In `diag-connected.txt` look at `kill_switch` (its filters, `everything else` last) and `service` (running, starts with Windows).
2. **A connection made to the PC through the tunnel lives on**: the kill switch is put in anew every 10 seconds, and Windows asks about open connections each time. From another node of the space, `ssh <the PC's address in the space>` (Windows' own firewall must let it in) and let it sit for 40 seconds, then type. Expect it to answer. If nothing on the PC takes connections, `ping -n 40` from there instead.
3. **Disconnected, the switch on, and a connection open from before.**
   ```powershell
   thinkpol kill-switch off; thinkpol disconnect; Start-Sleep 3
   $j = Start-Job $download -ArgumentList $file; Start-Sleep 8
   pktmon start --capture --comp $nic --pkt-size 128 --file-name C:\tp076\down.etl
   thinkpol kill-switch on; Start-Sleep 3
   probe
   Receive-Job $j -Wait
   pktmon stop; wire down
   thinkpol status; thinkpol diag > diag-down.txt
   ```
   Expect `000`, `000`, False, False, False, True for the LAN and an entry time above 0. The download ends after about 20 seconds, not 60. In the list: the servers' addresses, the LAN's own chatter (ARP, DHCP, this ssh connection, `224.0.0.*`, `239.*`, `ff02::*`, `fe80::*`), and **from** the download's server a few packets that nothing answers. Nothing **to** it after the first second, nothing to `<public-ip>` or `2001:db8::1`, no port 53 or 853. If the list is empty, or anything else is in it, keep `down.pcapng`.
4. **The servers out of reach.** Windows' own firewall keeps the PC from them:
   ```powershell
   thinkpol connect; Start-Sleep 10; probe
   New-NetFirewallRule -DisplayName tp076 -Direction Outbound -Action Block -RemoteAddress <entries> | Out-Null
   pktmon start --capture --comp $nic --pkt-size 128 --file-name C:\tp076\servers.etl
   Start-Sleep 45
   thinkpol status; probe
   pktmon stop; wire servers
   Remove-NetFirewallRule -DisplayName tp076
   Start-Sleep 30; thinkpol status; probe
   ```
   Expect step 1's answers first; then no link up, `000`, `000`, False, False, False, True, and 0 for the entry; at the end step 1's again without a command. The list is as in step 3, without the servers.
5. **The agent killed while connected.** The service is disabled first, or it is back in 5 seconds.
   ```powershell
   $j = Start-Job $download -ArgumentList $file; Start-Sleep 8
   sc.exe config thinkpol start= disabled
   taskkill /F /IM thinkpol.exe; Start-Sleep 2
   pktmon start --capture --comp $nic --pkt-size 128 --file-name C:\tp076\killed.etl
   probe
   thinkpol diag > diag-killed.txt
   Receive-Job $j -Wait
   pktmon stop; wire killed
   sc.exe config thinkpol start= auto; sc.exe start thinkpol; Start-Sleep 20
   thinkpol status
   ```
   Expect step 3's answers, the download over before its 60 seconds, and at the end a connected agent with no `connect` typed. The list is as in step 3, without the download's server. `diag-killed.txt` says the agent isn't running, and has the kill switch's filters and the service, stopped and not starting with Windows. (The LAN answers here even without allow-LAN: the split tunnel sends it direct, and what is direct stays so until the next start, RR18.)
6. **Without allow-LAN**, disconnected and the agent killed. ssh stops answering for a minute or two. As a task of Windows' own, so that it outlives the connection:
   ```powershell
   @'
   Set-Location C:\tp076; . .\probe.ps1
   $t = "$env:ProgramFiles\thinkpol\thinkpol.exe"
   & {
     try {
       & $t disconnect; & $t allow-lan off; & $t status
       pktmon start --capture --comp $nic --pkt-size 128 --file-name C:\tp076\alone.etl
       "--- disconnected"; probe
       sc.exe config thinkpol start= disabled
       taskkill /F /IM thinkpol.exe; Start-Sleep 2
       "--- killed"; probe
     } finally {
       pktmon stop
       sc.exe config thinkpol start= auto; sc.exe start thinkpol
       foreach ($i in 1..15) { Start-Sleep 3; & $t allow-lan on; if ($LASTEXITCODE -eq 0) { break } }
       "--- back"; & $t status
     }
   } *> alone.log
   '@ | Set-Content alone.ps1
   Register-ScheduledTask tp076 -User SYSTEM -RunLevel Highest -Force -Action (New-ScheduledTaskAction -Execute powershell.exe -Argument '-NoProfile -ExecutionPolicy Bypass -File C:\tp076\alone.ps1') | Out-Null
   Start-ScheduledTask tp076
   ```
   Two minutes later, over ssh again:
   ```powershell
   Unregister-ScheduledTask tp076 -Confirm:$false
   Get-Content alone.log; wire alone
   thinkpol connect; Start-Sleep 10; probe
   ```
   Expect twice `000`, `000`, False, False, False, **False for the LAN**, and an entry time above 0. In the list the servers' addresses, ARP, DHCP and multicast on the link; the other LAN machines' packets, this ssh connection's among them, only **to** the PC. At the end step 1's answers.
7. **An update with the switch on, then off.** The same program again stands for the update:
   ```powershell
   .\thinkpol.exe service install
   Start-Sleep 15; thinkpol status; probe
   thinkpol kill-switch off; thinkpol disconnect; Start-Sleep 3
   probe
   thinkpol diag > diag-off.txt
   ```
   Expect step 1's answers after the update. After `disconnect`: a page's code and True for everything but `page 6`, the router's lookup too; `diag-off.txt` has no filter under `guard` or `kill_switch`, but for other programs'.
8. **`rollback` leaves nothing.**
   ```powershell
   thinkpol kill-switch on; thinkpol connect; Start-Sleep 10
   sc.exe config thinkpol start= disabled
   taskkill /F /IM thinkpol.exe; Start-Sleep 2
   thinkpol rollback
   probe
   netsh wfp show filters file=filters.xml | Out-Null; (Select-String filters.xml -Pattern "<name>thinkpol" -AllMatches).Count
   ```
   Expect `none left:` lines, step 7's last answers and `0`.
9. **Undo.**
   ```powershell
   sc.exe config thinkpol start= auto; sc.exe start thinkpol; Start-Sleep 10
   thinkpol kill-switch off; thinkpol allow-lan off; thinkpol status
   Unregister-ScheduledTask thinkpol-session -Confirm:$false
   ```
   Set allow-LAN, the split tunnel and the mode back to what they were. The files in `C:\tp076` name servers and sites: send them privately, never into the repo, then delete the folder.

`page 6` proves nothing on a network without IPv6: there the list from the adapter does.

If the PC has no internet halfway: [recovery](../../docs/design/windows.md#recovery), or a restart of Windows (Restart, not Shut down) with the service disabled.

## Log
- 2026-10-15 created in backlog
- 2026-10-15 docs: board fix-ups (log order, refs, parked notes)
- 2026-12-12 docs: milestone M2w (owner, 2026-12-12); depends on W9 once filed, not on TP-047
- 2026-12-12 docs: depends_on TP-047 as the blocker until W9 is filed (TP-048 alone is done and read as startable)
- 2026-12-12 docs: updated to W10's row of windows.md r7 (approved); depends on TP-334 (W9)
- 2026-12-23 rewritten as one feature; absorbs TP-335
- 2026-12-23 backlog → in-progress — owner: agent-tp-076, branch: tp-076-windows-kill-switch
