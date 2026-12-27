---
id: TP-372
title: "A member picks the exit and the transport"
milestone: M5
area: netmap, agent, dataplane
stream: core
repo: thinkpol-vpn
size: L
depends_on: []
refs: [C1, D2, D3, docs/design/desktop-client.md#the-desktop-app]
owner: "agent-exit"
branch: "tp-372-exit-and-transports"
---

## Goal
A member picks the way out among those the admin offers to that machine, and which transport goes first to each server. Today the map alone decides both.

## Decisions
- [The desktop app](../../docs/design/desktop-client.md#the-desktop-app). The calls are fixed in `localapi.proto` (`SetExit`, `SetTransport`, `Status.exits`, `.exit`, `.relays`), the map's part in `netmap.proto` (`RulePresets.exits`, `Endpoint.fallback_only`).
- A machine offers only the exits its map lists. The list is the admin's explicit one: a chain the machine has for a rule, or to keep a path, is not an exit to pick.
- A picked exit stands in for the usual one in the space's default rule, the presets and the member's address rules. The space's other rules keep their chain.
- The picked transport goes first; the order of the others stays. When it fails they take over as today.
- A fallback-only transport comes after the others in the map, and picking it is refused.
- In the builder's description: `exits: [...]` on a device, `fallback: [...]` beside a link's `transports`.
- The command line gets the same: `tpol exit`, `tpol transport`.

## Won't handle
- A picked exit that the admin no longer offers, or a transport gone from the map: the space's choice is used until it is back.
- Buttons for the two settings in the admin app: later; its edits keep what the description says.
- A chain that `config.json`'s own `routing_rules` name: it keeps its chain, as the space's other rules do. The status doesn't look at those rules, so it can name another exit than a `default` rule there uses.
- The member's address rules: they come with TP-371, which uses the exit in use.

## Done when
In the lab, a connected device with two exits switches between them by the call alone, and a site sees the other address at once; a third chain it has only for a rule isn't offered. With `reality` and `udp` to a server, picking `udp` moves the link there, and cutting `udp` moves it back; as a fallback only, `udp` can't be picked and still takes over.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress — owner: agent-exit, branch: tp-372-exit-and-transports
- 2026-12-27 built in thinkpol-vpn and thinkpol-admin, both on this branch; `TestAMemberPicksTheExitAndTheTransport` is written and compiles, not yet run in the lab
- 2026-12-27 one review by two reviewers. `Status.exit` now follows the rules in force, so it is empty where they send the internet around the tunnel; the lab's map names its space, without which no server has a name
- 2026-12-27 in-progress → review — branch: desktop-lab, joined with TP-371 and TP-373. The lab shows every line of "Done when" (`TestAMemberPicksTheExitAndTheTransport`) and found no mistake
- 2026-12-27 review → done, merged: lint, unit tests and the full lab pass
