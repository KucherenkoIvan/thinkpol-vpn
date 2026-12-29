---
id: TP-458
title: "A wrong clock says so"
milestone: M5
area: clients
stream: clients
repo: thinkpol-vpn
size: S
depends_on: [TP-455, TP-456]
refs: [docs/design/transports.md#transports, docs/design/desktop-client.md#the-desktop-app]
owner: ""
branch: ""
---

## Goal
Two machines whose clocks differ by more than five minutes don't answer each other (`transport.MaxClockSkew`), and none of them says why: a joining says "Can't reach the space" for as long as it is let, and a machine in a space shows no links. A computer that starts two systems has its clock hours off often enough (one keeps the time in UTC, the other in local time). Seen on a clean Windows 11 whose clock was 8 hours ahead: nothing wrong was shown, and joining took 2 seconds once the clock was right.

## Proposal
- The boards where `p2p` machines meet say the time in their answer to the websocket's request (HTTP's `Date`). When the first two that answer both say that this machine's clock is off by more than `MaxClockSkew`, the clock is wrong. One board alone decides nothing.
- It is said where the failure is said now: the joining window ("This computer's clock is wrong: it says 04:12, and it is 20:12"), `thinkpol status`, the app's window, the report.
- thinkpol doesn't set the clock and doesn't count with a corrected one: a board isn't trusted with the time, only with a hint.
- Without boards (a space of servers only) nothing new is known, and nothing is said.

## Done when
A machine with its clock 8 hours off says so within the first try at joining, and the text goes away by itself once the clock is right. Tests with a fake relay whose `Date` differs.

## Log
- 2026-12-29 created in backlog, found while checking TP-452 on a clean Windows 11; proposed to the owner, not started
- 2026-12-29 backlog → later: rare, as most computers set their clock themselves, and nothing breaks for good; for after the first version, unless the owner wants it earlier
