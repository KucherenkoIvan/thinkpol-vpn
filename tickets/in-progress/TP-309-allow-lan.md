---
id: TP-309
title: "Allow-LAN reaches the local network, with the kill switch on or off"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-313]
refs: [docs/design/configuration.md#preferencespb]
owner: agent-tp-309
branch: tp-309-allow-lan
---

## Goal
With allow-LAN on, a member reaches a printer or a NAS on the network they are on, whether or not the kill switch is on.

## Decisions
- Only the private subnets the device is really on go direct, and they follow it as it roams (owner, 2026-12-06).
- DNS to the LAN while the tunnel is down stays refused (owner, 2026-11-12).

## Won't handle
- Public addresses on the local network: they go through the tunnel.

## Done when
In the lab: a device reaches a host on its own LAN with the kill switch on and off, and another private range still goes through the tunnel.

## Notes
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-309-allow-lan-own-lan.md`. Where they differ, this ticket wins.

## Log
- 2026-12-06 created in backlog (owner decision: allow-LAN works with the kill switch off)
- 2026-12-22 rewritten as one feature
- 2026-12-23 backlog → in-progress — owner: agent-tp-309, branch: tp-309-allow-lan
