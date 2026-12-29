---
id: TP-440
title: "A computer routes by a site's name"
milestone: M5
area: agent, dataplane
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-424, TP-430, TP-434]
refs: [docs/design/routing.md#dns]
owner: agent-sites
branch: tp-440-sites-on-computers
---

## Goal
A site that the space sends directly, or through one server, goes that way on a computer too. Today only a phone does it: on a computer a rule by name picks who is asked for the name, and the connection follows the rules by address.

## Decisions
- Owner, 2026-12-29: sites work on computers as they do on phones (TP-424).
- One address may serve several sites. A connection that a rule sends into the tunnel must not go direct because another site at the same address does.

## Settle first
One page before any code, to the orchestrator: how a connection on a Mac, on Windows and on Linux gets its site's name, what of the phone's way serves as it stands, what the kill switch lets out for a direct site, and what a wrong guess does. With the lines expected.

## Done when
In the lab, a computer in mode tunnel with the kill switch on reaches a site named by a direct rule from its own address though no list has the site's address, one off the rules from the exit's, and of two sites at one address each goes its own way. The member's own list takes a site by name.

## Log
- 2026-12-29 created in backlog, at the owner's yes
- 2026-12-29 backlog → in-progress — owner: agent-sites, branch: tp-440-sites-on-computers; it starts from TP-434's branch, whose ipstack it needs
