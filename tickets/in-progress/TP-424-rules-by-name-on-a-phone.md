---
id: TP-424
title: "A phone routes by a site's name"
milestone: M5
area: mobile
stream: clients
repo: thinkpol-vpn
size: L
depends_on: [TP-423]
refs: [R2, R4, docs/design/routing.md#routing-rules-and-dns]
owner: "agent-names"
branch: "tp-424-names"
---

## Goal
A rule by name, such as `domain-suffix:example.ru -> direct`, works on a phone, from the space's rules and from the member's own list. A country's list of addresses misses sites that are hosted elsewhere, and takes in foreign ones.

## Decisions
- Owner, 2026-12-28: after TP-423 and on top of it, on phones first. Computers keep to address ranges until they route in the app as well.
- One address may serve several sites. A connection that a rule sends into the tunnel must not go direct because another site at the same address does.

## Won't handle
- An app that looks names up by a service of its own, encrypted: the rules by address are all that counts for it, as far as the connection itself doesn't name the site.

## Done when
In the emulator: a site named by a rule sees the phone's own address though no list has its address, one off the rules sees the exit's, and of two sites at one address each goes its own way.

## Notes
- One page on how a connection gets its name comes before the code, and what a wrong guess does.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-names, branch: tp-424-names. The resolver answers a name that a rule by name decides with an address of the phone's own, and the way is chosen as the connection opens
