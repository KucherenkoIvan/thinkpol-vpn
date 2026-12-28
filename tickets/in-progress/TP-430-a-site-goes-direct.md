---
id: TP-430
title: "The admin page sends a site past the servers"
milestone: M5
area: thinkpol-admin
stream: clients
repo: thinkpol-vpn
size: S
depends_on: [TP-041, TP-428]
refs: [docs/design/desktop-client.md#the-desktop-app]
owner: agent-direct-sites
branch: tp-430-direct-sites
---

## Goal
An owner makes a site go out directly on every device from the page. Today "Add sites" only sends a site through a server, and a direct one is written into spec.yaml by hand.

## Decisions
Owner, 2026-12-28.
- A direct site is an ordinary rule of the map, `domain-suffix:<site> -> direct`, for every device. The map's format doesn't change.
- `SetSite` places it as it does a site sent through a server: in front of the rules that cover it, behind those for a name under it.
- A site has one way: made direct, it leaves the list of the server it went through, and the other way round.

## Won't handle
- The space's rules shown on a phone: the owner doesn't need them there.
- Ranges of addresses and lists by country: they stay in the file.

## Done when
On the page a site is made direct, sent through a server and taken away again; after each the built map has the rule where a connection to the site meets it first, and the rules written by hand are as they were.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-direct-sites, branch: tp-430-direct-sites
