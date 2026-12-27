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
owner: ""
branch: ""
---

## Goal
Members and admins meet one word for one thing in the command, `config.json`, the status, the app and the docs, and a one-page glossary says what each word means.

## Decisions
All four are the owner's, 2026-12-27:
- **Mode** is what a device sends into the space: `tunnel` or `lan`, everywhere. `network` goes from `config.json` and `-mode`, `overlay` from the API's names. Device or server is a machine's **kind**, as the map says already, in `config.json` and `status -json` too.
- **Local network** is the network around the device: `allow-lan` becomes `local-network`, `allow_lan` becomes `allow_local_network`.
- **Exit** is what a device picks, a chain. The server at its end is the **exit server**. **Egress** is a server's permission.
- **Plugin** is a transport in a program of its own: `transport_program_down` and `programs_down` become `transport_plugin_down` and `plugins_down`. The config key `program` stays: it is the file.

And with them: the status' `relays` becomes `servers`, since a relay passes on others' traffic; the state of the connection isn't called a tunnel (`ConnectionState`); a `Place` is only a seat in the map (`InstallSpace`); "controller" is the admin app wherever it means that program. No old names are kept.

## Won't handle
- `Link` and `Peer` in the code: renamed where a file is touched anyway.

## Done when
`docs/design/glossary.md`, one page linked from DESIGN.md, has the PRD's eight concepts and the words the code uses besides. The command, `config.json`, API, status, docs, the desktop app and the admin app use them, and the old ones are refused as any unknown key is.

## Notes
- The desktop app and the admin app change in the same ticket, in their own repositories.
- Every machine's `config.json` changes at the update.

## Log
- 2026-12-27 created in backlog
