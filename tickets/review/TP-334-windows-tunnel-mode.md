---
id: TP-334
title: "Windows: all traffic through the tunnel, without leaks"
milestone: M2w
area: dataplane/firewall
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-331]
refs: [D4, R4, docs/design/windows.md#addresses-mtu-and-routes, docs/design/windows.md#dns, docs/design/windows.md#firewall-two-owners-two-sessions]
needs_human: windows
owner: agent-tp-334
branch: tp-334-windows-tunnel
---

## Goal
Mode `tunnel` works on Windows as on macOS and Linux: the rules decide what goes direct, everything else and every DNS query goes through the tunnel, and IPv6 doesn't leak.

## Decisions
- The guard is built on the Windows Filtering Platform, on what TP-326's probe showed and nothing else. Library: `tailscale/wf` at a pinned commit if it can do what we need, else wireguard-windows' own calls (decision 11).
- While connected, DNS goes only through the tunnel: a resolver on the LAN is refused (decision 16, RR85).
- Many direct routes may install slowly; until they're in, that traffic goes through the tunnel (decision 14, RR82).

## Won't handle
- Another program's firewall rules that let its traffic pass before ours (RR78); `diag` lists them.
- Two full-tunnel VPNs at once: thinkpol says which adapter is in the way, and doesn't fight it.
- A change of the direct DNS upstreams while thousands of direct routes are going in starts them again from the first; their traffic goes through the tunnel meanwhile.
- A network that hands out a route to the device's own address in the space (DHCP option 121) keeps the tunnel from starting while the device is on it; the error names the route.

## Done when
On the owner's machine: a page shows the exit's address, DNS and IPv6 leak checks are clean, `domestic-direct` sends domestic addresses direct, and unplugging Wi-Fi for a cable keeps it working.

## Notes
- Read the probe's report first; plan B for each "no" is in `git show 76976bfb:tickets/backlog/TP-047-windows-dataplane.md`.
- The older texts: `git show 76976bfb:tickets/backlog/TP-333-windows-wfp-engine-adapter.md`, `git show 76976bfb:tickets/backlog/TP-334-windows-routes-all-the-wfp-guard-dns-on-the-tun.md`. Where they differ, this ticket wins.
- How it works: [`firewall`](../../internal/dataplane/firewall/doc.go) "Windows", [`routetable`](../../internal/dataplane/routetable/doc.go) "Windows: split routes", [`dns`](../../internal/dataplane/dns/doc.go) "Windows". What the design asked for and isn't built: [windows.md](../../docs/design/windows.md#firewall-two-owners-two-sessions).

### The session on Windows, about 20 minutes

Every block is **PowerShell run as administrator** (Windows PowerShell 5.1), in one window or over ssh from a machine on the same LAN, whose traffic stays direct. Only step 7 needs someone at the PC. The node has its keys and map from [the first reach](../../docs/design/windows.md#the-first-reach), and other VPN programs' tunnels are off.

Names: `<test-site>` is a page that shows the caller's address and that the space's rules send to an exit, `<other-site>` one they don't, `<domestic-site>` one with an address on the space's domestic list, `<router>` the LAN router's address, `<public-ip>` any address on the internet that answers over HTTP and isn't direct.

0. **A way back**, in case the PC can't be reached: in 40 minutes Windows takes thinkpol down by itself.
   ```powershell
   $do = New-ScheduledTaskAction -Execute cmd.exe -Argument '/c sc.exe config thinkpol start= disabled & taskkill /F /IM thinkpol.exe & ping -n 4 127.0.0.1 >nul & "%ProgramFiles%\thinkpol\thinkpol.exe" rollback'
   Register-ScheduledTask thinkpol-session -Action $do -Trigger (New-ScheduledTaskTrigger -Once -At (Get-Date).AddMinutes(40)) -User SYSTEM -RunLevel Highest -Force
   mkdir $HOME\tp334 -Force | Out-Null; cd $HOME\tp334
   Set-Alias thinkpol "$env:ProgramFiles\thinkpol\thinkpol.exe"
   ```
   Repeat the last two lines in every new window or ssh connection.
1. **The program, in mode `tunnel`.** `make build-windows` on the development machine, `bin/thinkpol.exe` into `$HOME\tp334`. First what the pages show without the tunnel:
   ```powershell
   thinkpol disconnect
   curl.exe -s https://<test-site>; curl.exe -s https://<other-site>
   Unblock-File .\thinkpol.exe
   .\thinkpol.exe service install
   $c = "$env:ProgramData\thinkpol\config.json"
   Copy-Item $c .\config.before.json
   (Get-Content $c -Raw) -replace '"mode":\s*"network"', '"mode": "tunnel"' | Set-Content $c -NoNewline
   thinkpol config check
   sc.exe stop thinkpol
   ```
   Expect the PC's own address from both pages, then `ok`. Windows starts the service again by itself:
   ```powershell
   Start-Sleep 10
   thinkpol connect
   thinkpol split-tunnel space
   thinkpol status
   ```
   Expect `health: ok`, `tunnel: running` and links up. A failure names a Windows call and a number: copy it.
2. **Each site its own way.**
   ```powershell
   curl.exe -s https://<test-site>; curl.exe -s https://<other-site>
   ```
   Expect the exit's address from the first, and from the second what the space's rules say (the address of step 1, if they send it direct). The same in a browser, if someone is at the PC. Look also at the network icon: Windows may say "No internet" while all works; write down what it says.
3. **DNS.**
   ```powershell
   Resolve-DnsName <test-site> -Type A
   Resolve-DnsName example.net -Type A
   Get-DnsClientNrptRule | Select-Object Namespace, NameServers
   ```
   Expect two answers and one rule, for `.`, with the node's own addresses. `Resolve-DnsName -Server <router>` says nothing here: the rule sends that to thinkpol too. A query over a plain socket to the router's port 53 must get no answer.
4. **Nothing but the links on the wire.** Everything into the tunnel, and a capture on the real adapter. `pktmon list` shows the adapter's Id; put it in place of `<id>`:
   ```powershell
   thinkpol split-tunnel off
   pktmon list
   pktmon start --capture --comp <id> --pkt-size 128 --file-name $HOME\tp334\wire.etl
   ipconfig /flushdns
   foreach ($u in 'https://<test-site>','https://<other-site>','https://<domestic-site>','https://example.net') { curl.exe -s -o NUL -w "%{http_code} $u`n" $u }
   curl.exe -6 -m 5 https://example.net
   curl.exe -m 5 "http://[2001:db8::1]/"
   Resolve-DnsName example.org -Server <router> -ErrorAction SilentlyContinue
   Resolve-DnsName example.org -Server 2001:db8::53 -ErrorAction SilentlyContinue
   pktmon stop
   pktmon etl2txt wire.etl --out wire.txt
   pktmon etl2pcap wire.etl --out wire.pcapng
   Select-String wire.txt -Pattern '(\S+) > (\S+?): ' | ForEach-Object { $_.Matches[0].Groups[1].Value + ' > ' + $_.Matches[0].Groups[2].Value } | Group-Object | Sort-Object Count -Descending | Select-Object Count, Name
   ```
   Expect a page's code (200, or a redirect's) from the four pages. In the list: the servers' addresses with the links' ports, and the LAN's own chatter (ARP, DHCP, this ssh connection, `224.0.0.*`, `239.*`, `ff02::*`, `fe80::*`). No port 53 or 853, no `2001:db8::*`, no site's address. If the list is empty, or anything else is in it, keep `wire.pcapng`.
5. **`domestic-direct`.**
   ```powershell
   thinkpol split-tunnel domestic-direct
   Start-Sleep 15
   curl.exe -s https://<domestic-site>; curl.exe -s https://<test-site>
   Find-NetRoute -RemoteIPAddress (Resolve-DnsName <domestic-site> -Type A | Where-Object IPAddress | Select-Object -First 1).IPAddress | Select-Object InterfaceAlias, NextHop
   thinkpol logs | Select-String "route table applied" | Select-Object -Last 3
   (Get-NetRoute | Where-Object RouteMetric -eq 29808).Count
   thinkpol status
   ```
   Expect the real adapter and the router for the domestic site, the exit's address from the test site, and `health: degraded` with `kill_switch_unsupported` alone: with `off` and `domestic-direct` a crash should leave the kill switch, which Windows doesn't have yet (TP-076). The log's `routes=` and `took=` are what decision 14 waits for: write them down. The count is thinkpol's routes past the tunnel, known by that metric: about `routes=`, never 0.
6. **What `diag` says.**
   ```powershell
   thinkpol diag > diag.txt
   Select-String diag.txt -Pattern "another program's"
   ```
   `diag.txt` lists the guard's filters, and any other program's that may decide before them, with the program and the adapter. With another VPN's program installed (its tunnel off) see whether it left any.
7. **From Wi-Fi to a cable**, at the PC. Connected over Wi-Fi, start `ping -t <public-ip>`, plug the cable in, turn Wi-Fi off, then the other way round. Expect the pings back within some 30 seconds each time. After each change:
   ```powershell
   thinkpol status
   curl.exe -s https://<test-site>
   ```
   Expect the same health as in step 5 and the exit's address. Then `thinkpol logs > log-moves.txt`.
8. **The agent killed.** The service is disabled first, or it is back in 5 seconds:
   ```powershell
   thinkpol split-tunnel space
   sc.exe config thinkpol start= disabled
   taskkill /F /IM thinkpol.exe
   Start-Sleep 5
   Resolve-DnsName example.net -Type A
   Resolve-DnsName example.net -Type A -Server <router>
   curl.exe -s -m 5 -o NUL -w "%{http_code}`n" http://<public-ip>
   netsh wfp show filters file=filters.xml | Out-Null; (Select-String filters.xml -Pattern "<name>thinkpol" -AllMatches).Count
   ```
   Expect both lookups to fail, the page by its address to answer (IPv4 goes direct until the kill switch, TP-076), and a count above zero.
9. **`rollback`.**
   ```powershell
   thinkpol rollback
   Resolve-DnsName example.net -Type A
   netsh wfp show filters file=filters.xml | Out-Null; (Select-String filters.xml -Pattern "<name>thinkpol" -AllMatches).Count
   Get-DnsClientNrptRule
   Get-NetRoute | Where-Object RouteMetric -eq 29808
   Get-NetAdapter thinkpol -ErrorAction SilentlyContinue
   ```
   Expect `none left:` lines, an answer, `0`, and nothing from the last three.
10. **Back, once more.** The killed agent's start cleans up by itself too:
    ```powershell
    sc.exe config thinkpol start= auto; sc.exe start thinkpol
    Start-Sleep 10
    thinkpol connect; Start-Sleep 10
    taskkill /F /IM thinkpol.exe
    Start-Sleep 20
    thinkpol status
    curl.exe -s https://<test-site>
    ```
    Expect it connected again without a command, and the exit's address.
11. **Undo.** To mode `network`, as it was:
    ```powershell
    thinkpol disconnect
    Copy-Item .\config.before.json "$env:ProgramData\thinkpol\config.json"
    sc.exe stop thinkpol
    Unregister-ScheduledTask thinkpol-session -Confirm:$false
    ```
    To remove thinkpol instead: `.\thinkpol.exe service uninstall`, and the last line. To keep mode `tunnel`: the last line alone. The files in `$HOME\tp334` name servers and sites: send them privately, never into the repo, then delete the folder.

If the PC has no internet halfway: [recovery](../../docs/design/windows.md#recovery), or a restart of Windows (Restart, not Shut down) with the service disabled.

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
- 2026-12-23 rewritten as one feature; absorbs TP-333
- 2026-12-23 backlog → in-progress — owner: agent-tp-334, branch: tp-334-windows-tunnel
- 2026-12-23 in-progress → review — built, reviewed once by two reviewers. Nothing of it has run on Windows: the session in the Notes is the proof of every "Done when". Unproven there too: IPv6 on a network that has it (RR15).
- 2026-12-23 merged; stays in review until its session on a Windows PC
- 2026-12-23 the session ran on a Windows 11 PC over ssh, all but step 7 (it has no Wi-Fi). As planned: each site its own way, DNS and IPv6 past the tunnel refused, `domestic-direct`, the kill, `rollback`, the restart (6.0 s to connected). `routes=8675 took=153ms` for a country's list, 75 MB of memory. Found and fixed: taking those routes out took 98 s, now 0.26 s. Seen and left alone: connections opened before the tunnel stay outside it (RR21, TP-076 cuts them); when the routes go, Windows takes the network for a public one for about a second and its own firewall cuts inbound connections it allows only on private ones. Stays in review for step 7, and for IPv6 routes, which that network doesn't have
