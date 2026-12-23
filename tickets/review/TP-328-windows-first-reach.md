---
id: TP-328
title: "Windows: reach the Mac over the tunnel"
milestone: M2w
area: dataplane
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-326]
refs: [docs/design/windows.md#tun, docs/design/windows.md#addresses-mtu-and-routes, docs/design/windows.md#dns, docs/design/windows.md#the-first-reach, docs/design/windows.md#coexistence]
needs_human: windows
owner: agent-tp-328
branch: tp-328-windows-first-reach
---

## Goal
A Windows machine is a device of the space in mode `network`: it reaches the other nodes by address and by name, over `reality` and `udp`, next to whatever other VPN runs on it. Internet traffic isn't touched yet.

## Decisions
- Wintun and winipcfg, one host route per node, a DNS rule for the space's names only, the TUN's network set to Private (decision 21).
- `tunnel` is refused until TP-334, naming `network` (decision 20). A Windows server is refused, as on macOS.

## Won't handle
- After a crash the node routes go with the adapter, until the agent runs again (RR69, as on macOS).
- A machine whose Group Policy has its own DNS rules: the space's names don't resolve, and status says so (RR83).
- A machine with IPv6 switched off in Windows, in a space whose nodes have IPv6 addresses: `up` stops with an error naming the setting. Any start there takes 10 s longer: Windows gives no sign that IPv6 won't come.
- While connected, a program that looks for games or printers on the LAN without choosing an interface may find none (RR100).
- Another program's adapter already named `thinkpol`: refused, naming it.

## Done when
From an elevated terminal on the owner's machine: `thinkpol.exe up -mode network -connect`, then ping and ssh to the Mac by address and by name, once over each transport, and again with another VPN's tunnel on.

## Notes
- Includes the loss redial's counters on Windows (was TP-329).
- The older texts: `git show 76976bfb:tickets/backlog/TP-327-windows-wintun-tun-netcfg-on-winipcfg-interface-binding.md`, `git show 76976bfb:tickets/backlog/TP-328-windows-a-windows-device-in-overlay-the-first-reach.md`. Where they differ, this ticket wins.
- What each part does and what it leaves is in the packages' docs, under "Windows": `tun`, `netcfg`, `routetable`, `dns`, `agent`.

### The owner's session, about twenty minutes at the PC

Names used below: `windows-pc` and `mac` are the two devices, `server-1` a Linux server with `ingress: true`, `relay: true` and an endpoint of each transport, `home` the space. Put yours in their place. Steps 1 and 2 are done before sitting down at the PC.

1. **The program.** On the development machine: `make build-windows`. The file is `bin/thinkpol.exe`.
2. **The map with the new node.** In the folder with `keys/`, `spec.yaml` and `map.bin`:

   ```sh
   thinkpol dev keygen node -out keys windows-pc
   ```

   In `spec.yaml` add the node and its paths (names need `space: {name: home}`):

   ```yaml
   nodes:
     # last in the list: a node without an address of its own takes the next free one
     - name: windows-pc
       kind: device
       lists: [ru]          # only if the other devices have it, and the same ones
   paths:
     - [windows-pc, server-1]
     - [windows-pc, server-1, mac]
     # and a path to the exit of each chain the rules use, as the other devices have
   ```

   ```sh
   thinkpol dev map rotate -keys keys -out map.bin spec.yaml
   thinkpol dev map inspect -keys keys -node-key keys/windows-pc.key map.bin   # note the Mac's and the PC's addresses
   mkdir for-windows
   cp bin/thinkpol.exe keys/space.pub map.bin for-windows/                     # bin/ is the checkout's
   cp keys/windows-pc.key for-windows/node.key
   ```

   Give the new `map.bin` to the server and the Mac as [the runbook](../../docs/runbook-pre-controller.md#rotating-and-distributing-the-map) says: every link has new credentials, so the whole space is down until each has it. Carry `for-windows` to the PC on a USB stick or over the LAN: it holds a private key. On the Mac turn on Remote Login (System Settings, General, Sharing).

3. **Put the files in place.** On the PC: Start, type `powershell`, choose "Run as administrator". With `for-windows` in Downloads (PowerShell, elevated):

   ```powershell
   cd $HOME\Downloads\for-windows
   Unblock-File .\thinkpol.exe
   .\thinkpol.exe prepare .
   $tp = "$env:ProgramFiles\thinkpol\thinkpol.exe"
   & $tp config init -mode network
   & $tp config check
   ```

   Expect `wrote C:\Program Files\thinkpol\thinkpol.exe and C:\ProgramData\thinkpol\space`, then `wrote ...config.json`, then `ok`.

4. **Connect over `udp`**, the other VPN programs' tunnels off (the same window, which stays busy):

   ```powershell
   & $tp up -mode network -connect -transports udp
   ```

   Expect, within some ten seconds, the lines `map applied`, `link up` with `transport=udp`, `DNS: the system asks the node for the space's names alone` and, up to a minute later, `the TUN's network is set to Private`. Where IPv6 is switched off in Windows, the start takes 10 seconds more. A firewall question about `thinkpol.exe` may come up: answer Cancel. An error says which Windows call failed and with what number: copy it.

5. **Reach the Mac.** A second window (PowerShell, elevated):

   ```powershell
   $tp = "$env:ProgramFiles\thinkpol\thinkpol.exe"
   & $tp status
   ping <the Mac's overlay address>
   ping mac.home.tpol.internal
   ping mac.home.thinkpol.internal    # the same machine
   ssh <user>@<the Mac's overlay address>
   ssh <user>@mac.home.tpol.internal
   Resolve-DnsName example.net        # any other name works as before
   ```

   Expect `health: ok` in the status and an answer from each. Not `nslookup`: it doesn't read Windows' name rules. If only the names fail, see whether the status says `space_names_not_resolved`. Exit the ssh sessions. Then keep the evidence:

   ```powershell
   & $tp diag > $HOME\Desktop\diag-udp.txt
   & $tp logs > $HOME\Desktop\log-udp.txt
   ```

   Then see which way the LAN's discovery goes, now and once more after step 9:

   ```powershell
   Find-NetRoute -RemoteIPAddress 239.255.255.250 | Select-Object InterfaceAlias, InterfaceMetric, RouteMetric
   ```

   While connected it may name `thinkpol` (RR100): write down what it says.

6. **The other way**, if wanted: from the Mac, `ping <the PC's overlay address>`. Windows answers pings on a Private network only with this rule on (second window; the undo is in step 11):

   ```powershell
   New-NetFirewallRule -Name thinkpol-session-ping -DisplayName "thinkpol session: ping" -Direction Inbound -Protocol ICMPv4 -IcmpType 8 -Profile Private -Action Allow
   ```

7. **Over `reality`.** In the first window press Ctrl+C, wait for the prompt, then:

   ```powershell
   & $tp up -mode network -connect -transports reality
   ```

   Repeat step 5, writing `diag-reality.txt` and `log-reality.txt`.

8. **Beside another VPN.** Leave `up` running and turn on the other VPN's tunnel, first the one that takes all the traffic. Wait half a minute and repeat step 5's checks (`diag-beside.txt`, `log-beside.txt`). The Mac still answers by address and name, and a page in the browser still goes the other VPN's way. Then the same with the other program. Then once more in the other order: stop `up`, leave the VPN on, start `up`.

9. **Stop, and look for leftovers.** Ctrl+C in the first window. In the second:

   ```powershell
   Get-NetAdapter -Name thinkpol -ErrorAction SilentlyContinue
   Get-ChildItem "HKLM:\SYSTEM\CurrentControlSet\Services\Dnscache\Parameters\DnsPolicyConfig" -ErrorAction SilentlyContinue | Where-Object Name -like "*3e9c5f1a-7d42-4c86-b0e7-5a1f08d6c2b4*"
   Get-NetRoute -DestinationPrefix "<the Mac's overlay address>/32" -ErrorAction SilentlyContinue
   ```

   Expect all three to print nothing.

10. **A crash.** Start `up` once more as in step 7, wait for `link up`, and in the second window:

    ```powershell
    taskkill /F /IM thinkpol.exe
    ```

    Repeat step 9's three commands: the adapter and the route are gone, the name rule is still there. `Resolve-DnsName example.net` works, `ping mac.home.tpol.internal` fails. Start `up` again in the first window: it reaches `link up` as before. Kill it once more, then:

    ```powershell
    & $tp rollback
    ```

    Expect `none left:` lines and `recorded: disconnected`. Step 9's commands print nothing again.

11. **Undo everything**, when done with it (second window, no `up` running):

    ```powershell
    & $tp rollback
    Remove-NetFirewallRule -Name thinkpol-session-ping -ErrorAction SilentlyContinue
    Get-NetFirewallApplicationFilter -Program $tp -ErrorAction SilentlyContinue | Get-NetFirewallRule | Remove-NetFirewallRule
    Remove-Item -Recurse "$env:ProgramFiles\thinkpol", "$env:ProgramData\thinkpol"
    Remove-Item -Recurse HKLM:\SOFTWARE\thinkpol -ErrorAction SilentlyContinue
    ```

    Delete `for-windows` from Downloads and the stick either way: it holds the PC's key. Leave the Wintun driver: another VPN may use it. To take the PC out of the space, take it out of `spec.yaml` and rotate the map again.

Send back the six files from the Desktop, privately (they name addresses), and the text of any error.

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
- 2026-12-23 rewritten as one feature; absorbs TP-327 and TP-329
- 2026-12-23 backlog → in-progress — owner: agent-tp-328, branch: tp-328-windows-first-reach
- 2026-12-23 in-progress → review — built; both reviews answered. Not verified: no Windows code has run, only compiled and read against the documentation and the library sources, and its deciding parts tested against fakes; the session in Notes is for the owner's machine
- 2026-12-23 the session on a real Windows 11 PC, run over ssh with the service instead of `up`: connected in a second over both transports and in two over `reality` alone, every node answers by address and by both names, 30 MB went each way intact. Nothing is left after a clean stop; after a kill only the name rule is, other names resolve, and `rollback` or the next start clears it. Another VPN's adapter was up throughout, without a full tunnel. Left: the same beside a VPN that takes all the traffic.
