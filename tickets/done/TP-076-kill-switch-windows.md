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

Every block is **PowerShell run as administrator** (Windows PowerShell 5.1), over ssh from a machine on the same LAN. The kill switch cuts ssh too, so allow-LAN stays on but in step 6, which runs by itself and undoes itself. Other VPN programs' tunnels are off. If ssh is lost, wait: step 6 gives it back after a minute or two, step 0 after 40. When many direct routes go, Windows takes its network for a Public one for about a second, and its own firewall may cut ssh: that isn't the kill switch.

Names: `<public-ip>` is an address on the internet that answers over HTTPS and that no rule sends direct, `<big-file>` a download of 100 MB or more at `https://` and such an address (not a name), `<router>` the LAN router's address, `<entry>:<port>` a server's address and its `reality` port, `<entries>` all the servers' addresses with commas between, `<id>` the real adapter's Id in `pktmon list`.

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
   # A name each time: thinkpol's resolver remembers what it was asked.
   $names = 'example.net','example.org','example.com','iana.org','ietf.org','rfc-editor.org','kernel.org','gnu.org'; $asked = 0
   function probe {
     Clear-DnsClientCache
     $name = $names[$script:asked++ % $names.Count]
     "page    " + (curl.exe -s -k --ssl-no-revoke -m 5 -o NUL -w "%{http_code}" "https://$page/")
     "page 6  " + (curl.exe -s -k --ssl-no-revoke -m 5 -o NUL -w "%{http_code}" "https://[2001:db8::1]/")
     "lookup  " + [bool](Resolve-DnsName $name -Type A -DnsOnly -QuickTimeout -ErrorAction SilentlyContinue)
     "router's lookup, UDP " + (askRouter)
     "router's lookup, TCP " + (curl.exe -s -m 5 -o NUL -w "%{time_connect}" "http://${router}:53/")
     "ping    " + (Test-Connection $page -Count 1 -Quiet)
     "LAN     " + (Test-Connection $router -Count 1 -Quiet)
     "entry   " + (curl.exe -s -k --ssl-no-revoke -m 5 -o NUL -w "%{time_connect}" "https://$entry/")
   }
   # By hand: Resolve-DnsName -Server would go where thinkpol's name rule says.
   function askRouter {
     [byte[]]$q = @(0,1,1,0,0,1,0,0,0,0,0,0,7) + [Text.Encoding]::ASCII.GetBytes('example') + @(3) + [Text.Encoding]::ASCII.GetBytes('net') + @(0,0,1,0,1)
     $u = New-Object Net.Sockets.UdpClient; $u.Client.ReceiveTimeout = 3000
     $from = New-Object Net.IPEndPoint ([Net.IPAddress]::Any, 0)
     try { [void]$u.Send($q, $q.Length, $router, 53); $u.Receive([ref]$from).Length -gt 0 } catch { $false } finally { $u.Close() }
   }
   # Ends by itself 10 seconds after nothing more arrives, or after 90.
   function download {
     Start-Process curl.exe -WindowStyle Hidden -PassThru -RedirectStandardOutput C:\tp076\download.txt -ArgumentList ('-s -k --ssl-no-revoke -m 90 --limit-rate 20k --speed-limit 1 --speed-time 10 -o NUL -w "%{size_download} bytes in %{time_total} s" ' + $file)
   }
   function ended($d) { $d.WaitForExit(); Get-Content C:\tp076\download.txt }
   function wire($name) {
     pktmon etl2txt "$name.etl" --out "$name.txt" | Out-Null; pktmon etl2pcap "$name.etl" --out "$name.pcapng" | Out-Null
     Select-String "$name.txt" -Pattern '(\S+) > (\S+?): ' | ForEach-Object { $_.Matches[0].Groups[1].Value + ' > ' + $_.Matches[0].Groups[2].Value } | Group-Object | Sort-Object Count -Descending | Select-Object Count, Name
   }
   '@ | Set-Content probe.ps1
   . .\probe.ps1
   ```
1. **The program, and connections open from before the tunnel.** `make build-windows` on the development machine, `bin/thinkpol.exe` into `C:\tp076`. `config.json` says `"mode": "tunnel"` ([TP-334](TP-334-windows-tunnel-mode.md), step 1). The download starts without the tunnel, so it stays on the real adapter once connected (RR21), until the kill switch cuts it.
   ```powershell
   Unblock-File .\thinkpol.exe
   .\thinkpol.exe service install
   thinkpol kill-switch off; thinkpol disconnect; thinkpol allow-lan on; thinkpol split-tunnel space; Start-Sleep 3
   $d = download; Start-Sleep 5
   thinkpol connect; Start-Sleep 15
   "still open: " + -not $d.HasExited
   pktmon start --capture --comp $nic --pkt-size 128 --file-name C:\tp076\before.etl
   thinkpol kill-switch on
   ended $d
   pktmon stop; wire before
   ```
   Expect `still open: True`, then an end some 35 seconds after the start, not 90. In the list: the servers' addresses, the LAN's own chatter (ARP, DHCP, this ssh connection, `224.0.0.*`, `239.*`, `ff02::*`, `fe80::*`), what the space's rules send direct, and **from** the download's server packets that nothing answers. Nothing **to** it after the first second. If the PC runs a browser or a messenger, their old connections end the same way and are made anew through the tunnel.

   Then all of it through the tunnel:
   ```powershell
   thinkpol split-tunnel off; Start-Sleep 5
   thinkpol status; probe
   thinkpol diag > diag-connected.txt
   ```
   Expect `health: ok` (no `kill_switch_unsupported`), a page's code, `000` for `page 6`, True for the lookup, the ping and the LAN, **False and 0 for the router's lookups**, and an entry time above 0. A failure names a Windows call and a number: copy it. In `diag-connected.txt` look at `kill_switch` (its filters, `everything else` last) and `service` (running, starts with Windows).
2. **A connection made to the PC through the tunnel lives on**: the kill switch is put in anew every 10 seconds, and Windows asks about open connections each time. From another node of the space, `ssh <the PC's address in the space>` (Windows' own firewall must let it in) and let it sit for 40 seconds, then type. Expect it to answer. If nothing on the PC takes connections, `ping -n 40` from there instead.
3. **Disconnected, the switch on.**
   ```powershell
   pktmon start --capture --comp $nic --pkt-size 128 --file-name C:\tp076\down.etl
   thinkpol disconnect; Start-Sleep 3
   probe
   pktmon stop; wire down
   thinkpol status; thinkpol diag > diag-down.txt
   ```
   Expect `000`, `000`, False, False, 0, False, True for the LAN and an entry time above 0. In the list the servers' addresses and the LAN's own chatter; nothing to `<public-ip>` or `2001:db8::1`, no port 53 or 853. If the list is empty, or anything else is in it, keep `down.pcapng`.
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
   Expect step 1's answers first; then no link up, `000`, `000`, False, False, 0, False, True, and 0 for the entry; at the end step 1's again without a command. The list is as in step 3, without the servers.
5. **The agent killed while connected.** The service is disabled first, or it is back in 5 seconds.
   ```powershell
   $d = download; Start-Sleep 8
   sc.exe config thinkpol start= disabled
   taskkill /F /IM thinkpol.exe; Start-Sleep 2
   pktmon start --capture --comp $nic --pkt-size 128 --file-name C:\tp076\killed.etl
   probe
   thinkpol diag > diag-killed.txt
   ended $d
   pktmon stop; wire killed
   sc.exe config thinkpol start= auto; sc.exe start thinkpol; Start-Sleep 20
   thinkpol status
   ```
   Expect step 3's answers, the download over before its 90 seconds, and at the end a connected agent with no `connect` typed. The list is as in step 3. `diag-killed.txt` says the agent isn't running, and has the kill switch's filters and the service, stopped and not starting with Windows. (The LAN answers here even without allow-LAN: the split tunnel sends it direct, and what is direct stays so until the next start, RR18.)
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
   Expect twice `000`, `000`, False, False, 0, False, **False for the LAN**, and an entry time above 0. In the list the servers' addresses, ARP, DHCP and multicast on the link; the other LAN machines' packets, this ssh connection's among them, only **to** the PC. At the end step 1's answers.
7. **What a country's list costs.** With `domestic-direct` the kill switch is in place even while off, and all its addresses go in anew every 10 seconds, in four places a family:
   ```powershell
   thinkpol split-tunnel domestic-direct; Start-Sleep 20
   thinkpol status
   $bfe = (Get-CimInstance Win32_Service -Filter "Name='BFE'").ProcessId; $agent = (Get-Process thinkpol).Id
   $before = Get-Process -Id $bfe, $agent | Select-Object Id, CPU
   Test-Connection $page -Count 60 | Measure-Object ResponseTime -Average -Maximum
   $before; Get-Process -Id $bfe, $agent | Select-Object Id, ProcessName, CPU
   thinkpol split-tunnel off
   ```
   Expect `health: ok`, 60 answers, a maximum near the average, and a few seconds of CPU at most between the two lists. More than that, or a `kill_switch_not_enforced`: write the numbers down. The first to go then are the forwarded packets' filters, half of the addresses.
8. **An update with the switch on, then off.** The same program again stands for the update:
   ```powershell
   .\thinkpol.exe service install
   Start-Sleep 15; thinkpol status; probe
   thinkpol kill-switch off; thinkpol disconnect; Start-Sleep 3
   probe
   thinkpol diag > diag-off.txt
   ```
   Expect step 1's answers after the update. After `disconnect`: a page's code and True or a time for everything but `page 6`, the router's lookups too (TCP if it answers there); `diag-off.txt` has no filter under `guard` or `kill_switch`, but for other programs'.
9. **`rollback` leaves nothing.**
   ```powershell
   thinkpol kill-switch on; thinkpol connect; Start-Sleep 10
   sc.exe config thinkpol start= disabled
   taskkill /F /IM thinkpol.exe; Start-Sleep 2
   thinkpol rollback
   probe
   netsh wfp show filters file=filters.xml | Out-Null; (Select-String filters.xml -Pattern "<name>thinkpol" -AllMatches).Count
   ```
   Expect `none left:` lines, step 8's last answers and `0`.
10. **Undo.**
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
- 2026-12-23 docs: windows.md's kill switch design gave way to what is built: one set of filters as on macOS, no second session (decision 18's entries on the LAN aren't told apart, so forwarded clients don't reach them either)
- 2026-12-23 in-progress → review — built, reviewed once by two reviewers. Nothing of it has run on Windows: the session in the Notes is the proof of every "Done when", and of what a country's list costs (step 7).
- 2026-12-23 the session ran on a real Windows 11 PC, every step of it, on this branch merged with master. With the switch on, nothing left the network adapter but to the servers and the LAN in each of these: disconnected; both servers cut off for 45 s; the agent killed while connected; disconnected and then killed, without allow-LAN (there the LAN was cut too). A download that was open before the tunnel broke within 2 s of the switch going on. The agent came back connected 1 s after its start, and the links 2 s after the servers did. An ssh connection from another node into the PC lived through 40 s of filter renewals. A country's list of 8,700 routes with the switch on: 0.3 s of CPU in 42 s for Windows' filtering service, 1.7 s for the agent, pings steady at 67 to 68 ms. `service install` over a running agent kept the switch in place. Switch off and disconnected: the network was free. After `rollback`: 0 filters left. Not proven: IPv6 on a network that has it (this one doesn't), forwarded traffic, a restart of Windows with the switch on.
- 2026-12-24 review → done — merged to master after v0.4.0; the session on the PC passed
