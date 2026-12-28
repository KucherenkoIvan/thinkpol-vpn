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
- `spec.yaml` has them for a node under `defaults:`, with the keys of `config.json`. The builder refuses a member's option there for a node that runs closed off, and a value out of bounds.
- The defaults of the last section a node could run hold while it runs, also when a map leaves the node out or asks for what it doesn't do: the kill switch never opens on the way back.
- `idle_check` is one option: with either end of it in `config.json`, the file's holds.
- `dns.upstream` takes effect at the next connect, a link's timings from its next answer on, `link_redial_interval_ms` from an endpoint's next dial.
- A device that joined for the tunnel has its kill switch as a stored choice (the design), so such a machine follows the space in its other options. So has the computer that a space begins on (TP-408): nobody asks there, and on with the tunnel is the safe way.
- After `thinkpol quit` the kill switch is off by the member's own choice, and the space doesn't turn it on again.
- A value the node can't use (an `idle_check` out of bounds, a transport it doesn't have) isn't taken and is reported like the other rejected parts of a map. The rest of the map is.

## Won't handle
- Going back from an own choice to the space's default. Until somebody needs it, removing `preferences.pb` does it.
- A restart (a crash or an update too) of a node that the newest map leaves out: that map has no defaults for it, so a kill switch that only the space turned on is off from then on (RR20).
- Two ends of a link that take a changed timing minutes apart. Meanwhile an idle link is checked as often as the shorter range says. With different `wakeup_limit_seconds` the end with the lower one closes a link that the other would keep; it is dialed again.
- A default for the timings of a transport that `config.json` doesn't list shows as `transport_not_allowed`: the admin app should give a node only those of the transports it has (TP-410).
- Policies, groups of nodes, and the apps outside the VPN on Android (R10, with the Android app).

## Done when
In the lab, a map with a default turns a device's kill switch on where nobody chose, and leaves a device alone whose member turned it off or whose file says off. A machine that joined by a link follows it too. The next map takes it back. Two nodes check their quiet link as the map says.

## Log
- 2026-12-27 created in backlog, the owner approved the design
- 2026-12-28 decision added: new config files leave out what nobody asked for
- 2026-12-28 backlog → in-progress — owner: agent-defaults, branch: tp-409-space-defaults
- 2026-12-28 in-progress → review — built and reviewed once by two reviewers, findings answered (one leak closed: a map that asks a device for what it does not do dropped the kill switch the space had turned on). The lab shows every line of "Done when", five times; lint, unit tests, the race runs near the change and the full lab pass on the merge with TP-408. thinkpol-admin has the other half on a branch of the same name: it goes in after this one, then `lab/tools` moves to it. Not tried: a real Mac or Windows PC
- 2026-12-28 review → done: merged. Nothing found in the second reading but the help text of `config init`, fixed. Lint of both repositories and the admin app's tests pass again on the merged code.
