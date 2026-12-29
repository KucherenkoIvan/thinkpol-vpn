---
id: TP-450
title: "A site whose rule is changed goes the new way on the next reload"
milestone: M5
area: dataplane
stream: clients
repo: thinkpol-vpn
size: M
depends_on: [TP-440]
refs: [docs/design/routing.md#dns]
owner: agent-site-rule
branch: tp-450-site-rule-at-once
---

## Goal
Somebody opens a site in the phone's browser, sets it to direct, tunnel or block in the app, and reloads: it goes the new way. Today it goes on as before "no matter what I pick" (owner, 2026-12-29, with the app list on; one site that the space sends direct by its address, and one that it doesn't). Only a change of the preset is seen at once.

## Settle first
See it happen in Chrome on the emulator, and say why. What is likely, and not proved: until a rule names the site its real address is given out with the upstream's time to live, up to five minutes, and the browser keeps that and its open connections. A changed rule leaves the VPN as it is, so nothing tells the browser to ask again. Rule out the rest: a name that never reaches the resolver, the app list, HTTPS records, a rule that isn't enforced.

## Won't handle
- A browser that looks names up by a service of its own ("Secure DNS" with a provider chosen): it never asks the device.

## Done when
On the emulator, in Chrome, with a page open before its site has a rule: direct, tunnel, block and no rule, one after another, each show on the first reload, or on the first one after ten seconds. For a site that the VPN leaves outside by its address and for one it doesn't, with the app list and without it. A connection of another app, to another address, lives through all of it.

A computer does as well, or the ticket says how long it takes there and why.

## Log
- 2026-12-29 created in backlog, from the owner's report
- 2026-12-29 backlog → in-progress — seen in Chrome on the emulator, and the cause is known
