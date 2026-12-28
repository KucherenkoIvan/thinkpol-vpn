---
id: TP-423
title: "On a phone everything direct goes direct"
milestone: M5
area: mobile
stream: clients
repo: thinkpol-vpn
size: M
depends_on: [TP-414]
refs: [R2, R3, docs/design/routing.md#routing-rules-and-dns]
owner: agent-direct
branch: tp-423-direct
---

## Goal
What the rules send direct leaves a phone directly, whatever the length of the list. Today only the 500 largest ranges do, as Android takes no more, and the rest goes through the exit node: most sites of a country's list, and a member's own direct addresses, with no word about it.

## Decisions
- Owner, 2026-12-28: the app filters by itself. The largest ranges stay outside the VPN as they are, at no cost to the battery; every other direct destination enters the TUN, and the app opens the connection itself, outside the tunnel.
- By the whole list and the member's own addresses. Names come with TP-424, which builds on this: what decides on a new connection must be able to look at more than its address later.
- Only what the rules send direct leaves this way. What becomes tunnelled by a change of the rules loses its direct connections at once.
- An app that isn't to use the tunnel (TP-420) doesn't get out this way either.

## Won't handle
- What Android was told to leave outside goes direct until the next connect, also once a new list no longer has it (as today).
- A packet in fragments, or of another protocol than TCP, UDP and ping, to a direct address that enters the TUN: dropped.
- Why a far end can't be reached: a TCP connection is refused or times out, a datagram gets no answer.
- The ranges a list lost when a core starts again: that makes a new VPN (RR109).

## Done when
In the emulator, with a list of thousands of ranges: a destination that isn't among the largest sees the phone's own address, by TCP and by UDP, and so does an address that the member set to direct; one off the list sees the exit's. A new list counts without a new VPN. The report says what a download over this path costs in speed and CPU, against one that Android leaves outside.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-direct, branch: tp-423-direct
- 2026-12-28 in-progress → review. Speed on an emulator, 100 MB: the app's own connections 580 Mbit/s and 0.8 s of the core's CPU time, what Android leaves outside 700 Mbit/s and none, the exit node 2.5 s of CPU time (its speed was the test's own limit). Memory: 71 MB with 200 connections open, 100 MB with 200 downloads at once
- 2026-12-28 found on the way and fixed: a core that started again asked for its VPN before it had read its stored list, so a new one was made, and one more after it, with packets in the clear between them (RR109)
- 2026-12-28 review → done. Merged as reviewed: the full lab ran on this very tree, and thinkpol-android has its leak check under the same branch name.
