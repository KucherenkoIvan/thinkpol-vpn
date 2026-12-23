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

## Done when
From an elevated terminal on the owner's machine: `thinkpol.exe up -mode network -connect`, then ping and ssh to the Mac by address and by name, once over each transport, and again with another VPN's tunnel on.

## Notes
- Includes the loss redial's counters on Windows (was TP-329).
- The older texts: `git show 76976bfb:tickets/backlog/TP-327-windows-wintun-tun-netcfg-on-winipcfg-interface-binding.md`, `git show 76976bfb:tickets/backlog/TP-328-windows-a-windows-device-in-overlay-the-first-reach.md`. Where they differ, this ticket wins.

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
- 2026-12-23 rewritten as one feature; absorbs TP-327 and TP-329
- 2026-12-23 backlog → in-progress — owner: agent-tp-328, branch: tp-328-windows-first-reach
