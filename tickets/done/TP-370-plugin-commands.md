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
- **The file goes to `plugins/` in the data directory,** which a server's container keeps, under the transport's name: what the plugin calls itself, or `-name`. `-options` takes the plugin's options from a file, since a key doesn't belong on a command line; without it a plugin added again keeps the ones it has.
- **The order:** copy, start the copy, move it into place, write the config; `remove` the other way round. A stop at any point leaves a config that names a program that is there.
- **`list`** shows name, version, whether it runs, and how many links use it.
- **`remove`** says which links use it and asks first. Those links go down; other ways to the same machine take over.
- `add` and `remove` need root and take effect with thinkpol's next start, which they say how to do: a node reads its config and makes its transports once, as it starts.

## Won't handle
- Fetching plugins from an address, updates by themselves, sending them to the space's other machines.
- A program of several files: one file is copied. The others go into it (Python's `zipapp`) or are installed for everybody.
- A machine whose only transport is the plugin: `remove` is refused, since thinkpol wouldn't start. Another transport goes into the config first.
- A thinkpol run with `-config` or `-data`: the commands know the default places, as the service does. There the file is copied and the config written by hand.
- Before that next start, a replaced or removed program that ends by itself is started again from what is there: the new file, or none, which the status then says.
- `remove` while thinkpol runs but doesn't answer: it says so and changes nothing. With thinkpol stopped it works.

## Done when
In the lab a machine gets a plugin, runs a link over it, and loses it again, each with one command.

## Log
- 2026-12-26 created and approved (owner)
- 2026-12-26 backlog → in-progress — owner: agent-tp-370, branch: tp-370-plugin-commands (cut from tp-369-transport-programs)
- 2026-12-27 in-progress → review: lint, unit tests and the lab test of the three commands pass. The lab found that add and remove refused a config whose last key is `transports`: fixed. By hand in a lab node: add as root, its trial's user, Ctrl-C at remove's question
- 2026-12-27 review → done, merged: lint, unit tests and the full lab pass
