---
id: TP-363
title: "The admin makes links and approves machines"
milestone: M4
area: control-plane
stream: administration
repo: thinkpol-admin
size: M
depends_on: [TP-039, TP-361]
refs: [A1, D7, docs/design/control-plane.md#a-device-joins-by-a-link]
owner: agent-links
branch: tp-363-links
---

## Goal
The admin's half of joining, as commands first: make a link, see who asked and with which code, approve or decline.

## Decisions
- The design is [A device joins by a link](../../docs/design/control-plane.md#a-device-joins-by-a-link) (owner, 2026-12-24).
- `tpol-admin link new <name> -via <server>`, `link list`, `approve`, `decline`. Each sends a map at once with only that change in it.
- The admin sees what the machine sent: name, system, version, and its two switches, overlay and tunnel (owner, 2026-12-24). The name and the switches can be changed while approving.
- **Overlay** on gives the machine paths to the other machines and them to it; off, it is nobody's peer. **Tunnel** on gives it the space's default exit; off, no way to the internet.

- **"Only that change":** the map is made from what the last one was built from, which the builder now keeps (the spec's text, the lists' hashes, the public keys) beside the link secrets. `map build` is what publishes the spec's edits; `map send` gives its map to the installed thinkpol. A folder whose last map isn't the one this machine runs is refused.
- An approved machine goes into the spec's file too, as if typed there, so the next `map build` has it. The spec has the two switches: `overlay: false`, `tunnel: false`.
- "To the other machines" is a path to every other device whose overlay is on, through the link's server, and through a second server for a device connected elsewhere.
- `approve` takes the six digits and refuses a machine with other ones.
- The key that requests are sealed to is in link-secrets.json, made with the first link.

## Won't handle
- The pages: with the canvas on a real space (TP-042).
- Tunnel off only gives the machine no rules and no exit. If its own server is an exit, a changed thinkpol on that machine could still send internet traffic out there: the server lets every member do that.
- `link list` says "connected" only for a machine this one has had a tunnel with. Any other one stays "approved, not seen from this machine yet".
- A server that refused or missed a map is not chased: the command waits a minute for the link's server and says so.
- Windows: the link commands can't reach the installed thinkpol there and say it doesn't answer, and the folder isn't locked.
- A server has 32 places, and a declined link holds one until its end date. The next link through it is refused.
- The computer dies in the middle of `approve`, or between the secrets' file and the map's: `link` commands then ask for `map send`. `map build` gets out of it; first check that the spec has the machine.

## Done when
In the lab the commands take a machine from a link to connected, with nobody copying a file.

## Log
- 2026-12-24 created in backlog
- 2026-12-24 docs: the owner's two switches (overlay, tunnel)
- 2026-12-24 backlog → in-progress — owner: agent-links, branch: tp-363-links (from TP-039's branch, for its contract)
- 2026-12-24 in-progress → review — both reviews answered; lint, tests and build pass on the Mac. Not checked: the whole way in the lab, which is the joint test with TP-039 and TP-362 once both are merged; the commands ran against a test's local API. thinkpol-admin takes this repo at TP-039's contract commit and has to move to one on `master` before its merge
- 2026-12-25 review → done — merged in thinkpol-admin (208a89a); its whole way in the lab is tested with TP-362
