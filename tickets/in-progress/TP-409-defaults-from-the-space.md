---
id: TP-409
title: "A node takes its defaults from the space"
milestone: M4
area: netmap, agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-385]
refs: [docs/design/configuration.md#defaults-from-the-space]
owner: agent-defaults
branch: tp-409-space-defaults
---

## Goal
The admin can say "the kill switch is on unless somebody turns it off" once, for the space. Today such a default is in each machine's own `config.json`, and a phone has no such file.

## Decisions
- [The design](../../docs/design/configuration.md#defaults-from-the-space) is the owner's, 2026-12-27: the member's choice, then `config.json`, then the map, then the built-in default.
- A node's section carries values, each one there or not. It doesn't say whether the space or the admin's own value for this node gave it.
- The options are the design's first two rows. The rest of the table needs nothing new here.
- A changed default takes effect as the same change by the member would, at once or at the next connect, and isn't written into `preferences.pb`.
- `config init` and joining write into `defaults` only what somebody asked for. Today they write every option, so a machine that joined by a link would never follow the space (found in TP-385).
- `thinkpol status -json` and the command that shows an option say where its value comes from: chosen here, this machine's file, the space, built in.
- A value the node can't use (an `idle_check` out of bounds, a transport it doesn't have) isn't taken and is reported like the other rejected parts of a map. The rest of the map is.

## Won't handle
- Going back from an own choice to the space's default. Until somebody needs it, removing `preferences.pb` does it.
- Policies, groups of nodes, and the apps outside the VPN on Android (R10, with the Android app).

## Done when
In the lab, a map with a default turns a device's kill switch on where nobody chose, and leaves a device alone whose member turned it off or whose file says off. A machine that joined by a link follows it too. The next map takes it back. Two nodes check their quiet link as the map says.

## Log
- 2026-12-27 created in backlog, the owner approved the design
- 2026-12-28 decision added: new config files leave out what nobody asked for
- 2026-12-28 backlog → in-progress — owner: agent-defaults, branch: tp-409-space-defaults
