---
id: TP-452
title: "A Windows PC lets the space's devices in, without a rule made by hand"
milestone: M5
area: agent/windows
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [docs/design/windows.md#inbound-the-windows-firewall]
needs_human: windows
owner: "agent-tp-452"
branch: "tp-452-windows-lets-devices-in"
---

## Goal
A device joins at a Windows PC, gets its maps from it and reaches the programs on it, and nobody opens Windows' firewall by hand. Today the PC takes the device's packets and Windows drops them: thinkpol makes no inbound rule, so the first map never gets across (TCP 4717 on the overlay address) and a ping has no answer.

## Decisions
- **The LAN switch means both directions** (owner, 2026-12-29): the space's nodes reach this computer and it reaches them. There is no second switch.
- That the TUN's network is "Private" isn't enough: Windows blocks what comes in there as well unless a rule lets it, and many programs' own rules are for Public networks alone.
- The map's port is open whenever the PC is in a space with a peer that may ask it. With LAN on in its section, every program is reachable. Both by rules of ours, on thinkpol's interface alone and from the space's addresses alone.
- The rules live as long as the connection: they go with a disconnect, a quit, another space and an uninstall, and a crashed run's go at the next start.
- A program that Windows was told to block stays blocked, for a block rule wins. Say so where the docs speak of it.

## Settle first
- Which rules Windows honours here: the Defender rules' own API, or ours in the filtering platform with the right to override. The simplest that lets a packet in on a stock Windows 11. No PowerShell and no `netsh`.
- Whether a Linux with its own firewall (`ufw`, `firewalld`) and a Mac with its firewall on keep a joining device from its map as well. If it is a few lines there, do it here; otherwise report it.

Settled: the first by the firewall's own rules, through its COM interfaces. A hard permit in the filtering platform lets a packet in with less code, but past every block rule too. The second is in "Won't handle".

## Won't handle
- **Linux with ufw or firewalld refusing by default:** a device that joins there gets no map from that machine, and LAN reaches nothing on it. An accept in a table of ours doesn't undo another table's drop, so it takes a rule inside theirs, one way for each. The owner allows the interface `thinkpol0`.
- **A Mac with its firewall on:** it decides by program, and may ask about or refuse `thinkpol`. Not tried.
- **"Cancel" answered to Windows' question about `thinkpol.exe`,** which only an `up` from a terminal was expected to bring: that block wins, and no device gets its maps there until the rule is removed ([windows.md](../../docs/design/windows.md#inbound-the-windows-firewall)).
- **Windows' firewall service stopped by hand while connected:** the rule stays after a disconnect, for an adapter that isn't there, until the next start, rollback or uninstall with the service running.
- **Windows' firewall service switched off for good:** nothing blocks then, and the log says every 5 s that changing the rule failed.
- **LAN off, and another program's own rule for Private networks:** that program is reachable, as before.

## Done when
On a stock Windows 11 with its firewall on: a device joins at the PC and has its map at once; `ping` and a program that listens on the PC answer it with LAN on, and don't with LAN off; another machine of the home network gets nothing new; after a disconnect and an uninstall no rule of ours is left.

## Notes
**On a real PC,** in an elevated PowerShell (over ssh too), with this branch's `thinkpol.exe` installed as the service. "Another device" is one of the space, "the home machine" is not in it; `<pc>` is the PC's overlay address, `<home>` its address at home. Paste this first; `rule` prints ours:

```powershell
function rule { $r = @(Get-NetFirewallRule -DisplayName 'thinkpol: nodes of the space' -ErrorAction SilentlyContinue); "rules: $($r.Count)"
  foreach ($x in $r) { $p = $x | Get-NetFirewallPortFilter
    "$($x.Enabled) $($x.Direction) $($x.Action) $($x.Profile) | $($p.Protocol) $($p.LocalPort) | from $(($x | Get-NetFirewallAddressFilter).RemoteAddress) | on $(($x | Get-NetFirewallInterfaceFilter).InterfaceAlias) | $(($x | Get-NetFirewallApplicationFilter).Program)" } }
function hear($port) { $l = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Any, $port); $l.Start(); $l }
```

1. No rule made by hand is left: `Get-NetFirewallPortFilter | ? LocalPort -eq 4717 | Get-NetFirewallRule | fl DisplayName,Action`, and `Get-NetFirewallApplicationFilter | ? Program -like '*thinkpol.exe' | Get-NetFirewallRule | fl DisplayName,Action`. Remove what they show but ours (`Remove-NetFirewallRule -DisplayName ...`), blocks above all. `Get-NetFirewallProfile | ft Name,Enabled` says True three times.
2. LAN on, `thinkpol connect; rule`. Expect `rules: 1`, `True Inbound Allow Any | Any Any | from` the space's networks (IPv4, and IPv6 if it has it) `| on thinkpol | Any`. `thinkpol logs` says that the machine's own firewall lets the space's nodes in, and not that changing the rule failed.
3. `Get-NetFirewallApplicationFilter | ? Program -like '*powershell.exe' | Get-NetFirewallRule` prints nothing, or remove what it does: a block would win, and an allow would let the home machine in. `$l = hear 8099`; leave a question from Windows unanswered. Another device: `ping <pc>` answers and `nc -vz <pc> 8099` connects. The home machine: `nc -vz -w 3 <home> 8099` and `nc -vz -w 3 <home> 4717` time out.
4. The PC keeps what it was told to block: `New-NetFirewallRule -DisplayName tp452 -Direction Inbound -Action Block -Protocol TCP -LocalPort 8099`. Another device: `nc -vz -w 3 <pc> 8099` times out, ping answers. `Remove-NetFirewallRule -DisplayName tp452`.
5. LAN off for the PC in the admin app (tunnel on, so that it stays connected), then `rule`. Expect one rule: `TCP 4717`, the same networks, `on thinkpol`, the installed `thinkpol.exe`. Another device: no ping, no 8099.
6. LAN still off: a new device joins at the PC and has its map within seconds. LAN on again: `rule` is as in 2, and step 3 passes.
7. `thinkpol mode tunnel; thinkpol kill-switch on; rule`, and step 3 again, from another device. Put both back.
8. `thinkpol disconnect; rule`: `rules: 0`. `thinkpol connect; rule`: 1.
9. Two crashes in a row: `taskkill /F /IM thinkpol.exe; sleep 12; taskkill /F /IM thinkpol.exe; sleep 20; rule`: 1, and another device's ping answers.
10. A crash without a next start: `sc.exe config thinkpol start= disabled; taskkill /F /IM thinkpol.exe; sleep 10; rule`: 1, and not `on Any`: the adapter has gone, and the rule must stay its alone. `& "$env:ProgramFiles\thinkpol\thinkpol.exe" rollback; rule`: 0. `sc.exe config thinkpol start= auto; sc.exe start thinkpol; thinkpol connect`.
11. With a second space: `thinkpol space <name>; rule`: 1, from that space's networks.
12. Restart Windows with connect-on-boot on, wait for `thinkpol status` to say connected; `rule`: 1.
13. `$l.Stop()`; `thinkpol quit; rule`: 0. `thinkpol start; thinkpol connect; rule`: 1. `thinkpol service uninstall; rule`: 0.

If `rule` says 0 while connected, `thinkpol logs` names the call that Windows refused and its number.

## Log
- 2026-12-29 created in backlog, from the first test with another person: two Windows PCs in two homes, a space without a server
- 2026-12-29 backlog → in-progress — owner: agent-tp-452, branch: tp-452-windows-lets-devices-in
- 2026-12-29 in-progress → review. One rule in Windows' own firewall, through its COM interfaces and without a new dependency. Reviewed by two. Fixed: the rule was there only after the links, so a first question for the maps could be dropped; it said "devices" where servers get in too; the docs that list what a rollback removes; two steps of the checklist. Not checked: anything on a real Windows, for which the Notes have the steps. For the owner: with this rule the TUN's network needn't be Private any more (decision 21), and as Public it would keep other programs' own rules from holding with LAN off.
- 2026-12-29 merged; the full lab passed on the merged tree. Stays in review until the Notes' steps ran on a real Windows
- 2026-12-29 the Notes' steps on a clean Windows 11 (a virtual machine), with a Linux device in the same space. Pass: 1, 2, 3, 4, 8, 9, 10, 13 without the uninstall; the device joined with no rule made by hand. Learned in step 3: when a program with a window opens a port, Windows asks about it, and from that moment to "Allow" it keeps a block for that program, which wins over our rule, so the space doesn't reach it either. After "Allow", or for a program Windows doesn't ask about, the space reaches it; the home network reaches only what was allowed. Open: 5, 6, 7 (they need an exit in the space), 11, 12, the uninstall
- 2026-12-29 the rest of the Notes' steps on the clean Windows 11, but the uninstall, which is checked with TP-455's setup. Pass: 5 (LAN off: one rule, TCP 4717 for the installed `thinkpol.exe`; the space reaches nothing at the PC, and the PC's internet goes through the space's exit), 7 (tunnel with the kill switch: the space gets in, the home network doesn't), 11, 12 (after a restart the rule is there 75 s after Windows began to start, the first link 11 s later). Step 6 can't be done as written: a device joins at a PC only with Ingress, which needs LAN. Checked instead: with LAN off a new map from the PC reached the server and through it the other device within seconds, and with LAN on again step 3 passes. Seen once: at a restart in which Windows installed its updates on a slow disk, the service missed Windows' 45 s for a start (event 7009), and Windows doesn't try such a start again
- 2026-12-29 step 13's uninstall, with TP-455's setup on the clean Windows 11: no rule is left, also with the kill switch on. All the Notes' steps have run
