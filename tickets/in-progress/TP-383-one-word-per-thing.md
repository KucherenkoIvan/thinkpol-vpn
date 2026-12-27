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

## Done when
The command, `config.json`, API, status, docs, the desktop app and the admin app use the glossary's words, and the old ones are refused as any unknown key is.

## Notes
- The desktop app and the admin app change in the same ticket, in their own repositories.
- Every machine's `config.json` changes at the update.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 the owner answered the glossary draft: node everywhere, entry and exit node, join request, join code, rejected; the glossary is in docs/design, the words for device and server wait
- 2026-12-27 the owner approved one rank of nodes: the words for device and server are TP-395's
- 2026-12-27 backlog → in-progress — owner: agent-words, branch: tp-383-one-word-for-each-thing
