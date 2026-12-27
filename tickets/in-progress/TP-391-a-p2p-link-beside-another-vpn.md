---
id: TP-391
title: "A p2p link takes the way that stays open beside another VPN too"
milestone: M5
area: agent
stream: core
repo: thinkpol-vpn
size: S
depends_on: [TP-389]
refs: [N4, docs/design/overlay.md#p2p-links-hole-punching]
owner: orchestrator
branch: tp-391-p2p-beside-another-vpn
---

## Goal
On a Mac with another VPN connected a p2p link still ends every 15 to 20 seconds. That VPN's interface says its network is all of `100.0.0.0/8`, a device refuses learned addresses inside its own networks, and the address at which the far end stays reachable, inside the operator's network, begins with 100 as well. So the link is left with the way that TP-389 made second best.

## Decisions
- A device refuses only its own addresses, the broadcast ones and the space's network; no longer the networks it is attached to. Its p2p links leave by the physical network, so none of them leads into another VPN. It is TP-381's rule, brought forward as it is there: two devices in one house need it.
- A server still refuses the networks it is attached to.

## Won't handle
A link that has only the second-best way still ends within seconds.

## Done when
On a Mac with another VPN connected the link holds.

## Log
- 2026-12-27 created in in-progress; owner: orchestrator, branch: tp-391-p2p-beside-another-vpn
