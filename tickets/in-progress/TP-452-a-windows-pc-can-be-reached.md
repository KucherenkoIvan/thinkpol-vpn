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

## Done when
On a stock Windows 11 with its firewall on: a device joins at the PC and has its map at once; `ping` and a program that listens on the PC answer it with LAN on, and don't with LAN off; another machine of the home network gets nothing new; after a disconnect and an uninstall no rule of ours is left.

## Log
- 2026-12-29 created in backlog, from the first test with another person: two Windows PCs in two homes, a space without a server
- 2026-12-29 backlog → in-progress — owner: agent-tp-452, branch: tp-452-windows-lets-devices-in
