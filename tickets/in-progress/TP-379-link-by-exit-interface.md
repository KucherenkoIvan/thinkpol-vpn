---
id: TP-379
title: "A server's link to the next server can leave by its exit interface"
milestone: M5
area: supervisor, netmap, builder
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [S4, docs/design/server-agent.md, docs/design/configuration.md]
needs_human: null
owner: agent-link-interface
branch: tp-379-link-by-exit-interface
---

## Goal
In a chain, whoever watches a server's network sees which server it passes traffic on to. With this, the link to the next server goes through the interface the exit traffic can already use (`server.egress.interface`, such as a tunnel to another provider): the first server's network shows only that provider, and the next server never sees the first one's address.

## Decisions
- The owner, 2026-12-27: "let's do it".
- Per link and transport, in the map, because the order in a link's list already says what goes first and what takes over: a link can go through the interface first and directly as the fallback, or only through it, which then stops when the interface is gone.
- thinkpol neither makes the interface nor knows who is behind it.
- Off unless the admin says so. Devices: not now.

## Won't handle
- Whoever sees both ends, the provider behind the interface included, can still match time and size of the traffic.
- The same address, port and protocol both through the interface and directly in one link: refused by the builder, the kernel couldn't tell them apart.

## Done when
In the lab, a server with the setting reaches the next one through the interface: nothing goes to the next server's address by the normal uplink, also in the moment the interface goes away, and the fallback takes over where the link has one. Members' traffic and other links go as before. On a server without the interface that way isn't tried and the status says why.

## Log
- 2026-12-27 created in in-progress, owner: agent-link-interface, branch: tp-379-link-by-exit-interface
