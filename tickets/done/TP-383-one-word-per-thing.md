---
id: TP-383
title: "One word for each thing: mode, local network, exit, plugin"
milestone: M5
area: cmd, agent, localapi, docs
stream: clients
repo: thinkpol-vpn
size: M
depends_on: [TP-380, TP-382]
refs: [D8, docs/design/configuration.md#configjson]
owner: "agent-words"
branch: "tp-383-one-word-for-each-thing"
---

## Goal
Members and admins meet one word for one thing in the command, `config.json`, the status, the apps and the docs: the words of the [glossary](../../docs/design/glossary.md).

## Decisions
All the owner's, 2026-12-27:
- **Mode** is what the service takes into the space: `tunnel` or `lan`, everywhere. `network` goes from `config.json` and `-mode`, `overlay` from the API's names.
- **Overlay** is the space's WireGuard network, never a mode. A join request's switches are `tunnel` and `lan`. So are a node's in the space's file: `overlay: false` becomes `lan: false`.
- **Local network** is the network around the machine: `allow-lan` becomes `local-network`, `allow_lan` becomes `allow_local_network`.
- **Node** is a machine that is part of a space, in the apps and the command's output too; **machine** is any computer.
- **Exit** is what a member picks, a chain. The node at its end is the **exit node**, the one a node connects to first the **entry node**.
- **Join request** and **join code**, not request and code. What a node leaves out of its map is **rejected**; **declined** is what an admin says to a join request.
- **Plugin** is a transport in a program of its own: `transport_program_down` and `programs_down` become `transport_plugin_down` and `plugins_down`. The config key `program` stays: it is the file.
- **Admin**, **member**, **node's owner**; a **user** is only an account on a computer.

And with them: the state of the connection isn't called a tunnel (`ConnectionState`); a `Place` is only a seat in the map (`InstallSpace`); "controller" is the admin app wherever it means that program. No old names are kept.

## Won't handle
- `Link` and `Peer` in the code: renamed where a file is touched anyway.
- `kind` in the space's file, `mode: server` in `config.json`, and the status' `relays`: they go with TP-395, right after this.
- The API's `route_scope`, `SetRouteScope` and `unknown_route_scope`: they are the mode, but `mode` there still says device or server. TP-395 frees the word and takes it. Their values are the modes' already.
- The command group `tpol-admin link`: it makes and answers join links; its texts say so.
- Names inside `internal/agent/programs.go` and the package `program` say program where the glossary's word is plugin: nobody outside the code sees them.
- Tickets that are done or in review keep the words they were written with, also in their steps.

## Done when
The command, `config.json`, API, status, docs, the desktop app and the admin app use the glossary's words, and the old ones are refused as any unknown key is.

## Notes
- The desktop app and the admin app change in the same ticket, in their own repositories.
- Every machine's `config.json` changes at the update.
- Every old word that reached a person or a file:

| Where | Old | New |
|---|---|---|
| `config.json`, `-mode` | `mode: network` | `mode: lan` |
| `config.json` | `device.defaults.allow_lan` | `device.defaults.allow_local_network` |
| flag | `-device.defaults.allow-lan` | `-device.defaults.allow-local-network` |
| command | `thinkpol allow-lan` | `thinkpol local-network` |
| command | `thinkpol join -overlay`, `<link>` | `thinkpol join -lan`, `<join link>` |
| `join.json`, join request | `overlay` | `lan`; `join.json` refuses keys it doesn't know |
| API, schema 7 | `ROUTE_SCOPE_ALL`, `ROUTE_SCOPE_OVERLAY` | `ROUTE_SCOPE_TUNNEL`, `ROUTE_SCOPE_LAN` |
| API | `Status.tunnel`, `Tunnel`, `TUNNEL_*` | `connection`, `ConnectionState`, `CONNECTION_STATE_*` |
| API | `SetAllowLAN`, `allow_lan`, `lan_subnets` | `SetAllowLocalNetwork`, `allow_local_network`, `local_network_subnets` |
| API | `TransportProgram`, `programs`, `programs_down` | `TransportPlugin`, `plugins`, `plugins_down` |
| API | `WaitingRequest`, `JoinProgress.code`, `JoinRequest.overlay` | `WaitingJoinRequest`, `join_code`, `lan` |
| API | `health.not_allowed` | `health.rejected` |
| API | `PublicListener.rejected`, `links_rejected` | `refused`, `links_refused` |
| problem code | `transport_program_down` | `transport_plugin_down` |
| problem code | `exit_no_handshake` | `exit_node_no_handshake` |
| the map | `Chain.exit`, `Endpoint.by_exit_interface` | `exit_node`, `by_egress_interface` |
| status text | `tunnel: running` | `connection: running` |
| status text | `routes: overlay only` | `mode: lan` |
| status text | allow-lan on/off, left out | local network on/off, rejected |
| status text, log | exit interface | egress interface |
| errors, help | operator, entries, exit (the node), request, code, link (of an invite) | node's owner, entry nodes, exit node, join request, join code, join link |
| `spec.yaml` | a node's `overlay` | `lan` |
| `spec.yaml` | a chain's `exit` | `exit_node` |
| `spec.yaml` | a link's `by_exit_interface` | `by_egress_interface` |
| command | `tpol-admin link approve -overlay`, `<code>` | `-lan`, `<join code>` |
| `tpol-admin map inspect` | a chain's `exit`, by the exit interface | `exit node`, by the egress interface |
| admin app | exit for 3, link expired, two machines named | exit node for 3, invite expired, two nodes named |
| admin app's API | `machines`, `exits`, `exit`, `code` | `nodeCount`, `exitNodes`, `exitNode`, `joinCode` |
| desktop app | The exit doesn't answer | The exit node doesn't answer |
| desktop app | Reach other machines | Reach other nodes |
| desktop app | Show code…, Link, whoever sent the link | Show join code…, Join link, whoever sent the join link |
| desktop app | Another machine used the link, The link has ended, Not a whole link | the same with "join link" |
| docs | network map, controller, member's operator, Overlay-only routes | map, admin app, node's owner, mode `lan` |
| docs | `runbook-pre-controller.md` | `runbook-by-hand.md` |

- The last map's spec stays in `keys/link-secrets.json` with its old keys, so `tpol-admin serve` and `link` refuse a space ("the last map's spec: unknown field") until `spec.yaml` is edited and `map build` and `map send` have run. Tried on a space made with the program from before.
- A join that is pending during the update has to be started again: the service refuses its old `join.json`, naming the file to remove.
- Earlier maps in the old format are no longer offered for restoring, as those of any older format.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 the owner answered the glossary draft: node everywhere, entry and exit node, join request, join code, rejected; the glossary is in docs/design, the words for device and server wait
- 2026-12-27 the owner approved one rank of nodes: the words for device and server are TP-395's
- 2026-12-27 backlog → in-progress — owner: agent-words, branch: tp-383-one-word-for-each-thing
- 2026-12-27 renamed in thinkpol-vpn, thinkpol-admin and thinkpol-tray; the table is in the Notes. Mine, from the glossary: `by_egress_interface`, since the config key is `server.egress.interface`; `refused` for a listener's links, since rejected is a part of a map. The PRD's line on REALITY keeps "client → entry links"
- 2026-12-27 one review, by Grok and go-paranoid. Fixed: old `join.json` read with its switch dropped, `network` in the `-mode` texts, `takeWaitingJoinRequest` for a connect, three comments with exit node for the egress interface, the TP-085 plan's status line, a tunnel "meant up" in the status, links that are join links, "New link" beside an invite, owner for admin in thinkpol-admin's rules. Wrong: `entries_skipped` (a map's entries), "no link" on a card (to a server)
- 2026-12-27 in-progress → review
- 2026-12-27 review → done — merged to master
