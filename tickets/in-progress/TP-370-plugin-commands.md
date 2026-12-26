---
id: TP-370
title: "Add, list and remove transport plugins with one command"
milestone: M4
area: cli
stream: transports
repo: thinkpol-vpn
size: S
depends_on: [TP-369]
refs: [C2]
owner: agent-tp-370
branch: tp-370-plugin-commands
---

## Goal
`tpol plugin add <file>`, `tpol plugin list`, `tpol plugin remove <name>`: nobody copies files into root's folders or edits the config by hand (owner, 2026-12-26: "an easy way to install/uninstall and manage plugins").

## Decisions
- **`add`** starts the program once, as the plugin user, and shows what it says about itself: name, version, contract. Then it copies the file to where only root can write and turns the transport on in the config. A newer file under the same name replaces the old one.
- **`list`** shows name, version, whether it runs, and how many links use it.
- **`remove`** says which links use it and asks first. Those links go down; other ways to the same machine take over.
- `add` and `remove` need root, take effect without a restart of thinkpol if that is little work, and otherwise say that one is needed.

## Won't handle
- Fetching plugins from an address, updates by themselves, sending them to the space's other machines.

## Done when
In the lab a machine gets a plugin, runs a link over it, and loses it again, each with one command.

## Log
- 2026-12-26 created and approved (owner)
- 2026-12-26 backlog → in-progress — owner: agent-tp-370, branch: tp-370-plugin-commands (cut from tp-369-transport-programs)
