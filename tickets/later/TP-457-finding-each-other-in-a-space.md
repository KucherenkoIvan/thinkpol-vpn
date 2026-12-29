---
id: TP-457
title: "Programs find each other in a space as on a home network"
milestone: later
area: dataplane
stream: core
repo: thinkpol-vpn
size: L
depends_on: []
refs: [docs/design/overlay.md#data-plane-every-node-one-binary]
needs_human: decision
owner: ""
branch: ""
---

## Goal
A game's list of worlds on the local network shows a friend's over the space, and a printer or a screen is found by itself. Such programs ask by broadcast and multicast, which thinkpol drops today, so only what is reached by an address or a name works. Some games also treat a world from that list differently from one whose address was typed in.

## Decisions
- We add it (owner, 2026-12-29), after the MVP. The design comes first, for the owner's approval.
- Proposed: a switch of the space, off by default; phones stay out unless their member turns it on, for each broadcast could wake a link.
- To settle: who hears whom (every member learns a computer's name and what it offers), which groups are carried, how much one node may send, and what becomes of the home network's own broadcasts, which Windows sends into the TUN (RR100).

## Done when
After the design.

## Log
- 2026-12-29 created in later, from the first test with another person: two Windows PCs in two homes, a space without a server
