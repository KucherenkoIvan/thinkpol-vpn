---
id: TP-362
title: "A machine joins a space by a link"
milestone: M4
area: agent
stream: administration
repo: thinkpol-vpn
size: L
depends_on: [TP-039]
refs: [D7, D8, docs/design/control-plane.md#a-device-joins-by-a-link]
owner: agent-join
branch: tp-362-join
---

## Goal
Whoever gets a link pastes it into `tpol join`, reads out six digits, and is connected once the admin approves. No files are copied by hand.

## Decisions
- The design is [A device joins by a link](../../docs/design/control-plane.md#a-device-joins-by-a-link) (owner, 2026-12-24).
- The service does the joining, through the local API; `tpol join <link>` shows its progress and may be closed. The tray app will use the same calls.
- (owner, 2026-12-24) The machine that opened the link joins, and the service sends all details by itself: host name, system, thinkpol's version. Nobody is asked for them.
- (owner, 2026-12-24) Two switches, one independent of the other, go with the request: `-overlay` (reach the space's machines and be reached) and `-tunnel` (internet traffic through the space). Both are on unless said otherwise; both off is refused. `-name` asks for another name than the host's. With `-tunnel` on, the machine runs in mode `tunnel`, without it in `network`; the map does the rest.
- The service runs without a space until then, and says so in the status.
- The first map is taken only inside the tunnel, and only if the signing key from the link signed it.
- Keys are made on this machine and never leave it.

## Won't handle
- A machine that is already in a space: refused, with the way to leave it.
- A link opened by a click: with the tray app (TP-050); it hands the link to the same call.
- Servers: later.
- A machine that is on but offline from before the link's end until more than ten minutes after it, and approved meanwhile: it says the link has expired; the admin sends a new one. Going on would leave a truly dead link "connecting" for days.
- A link pasted in the second or two in which its server takes a new map: it may be called expired. Pasting it again works.
- The same link after `join -cancel`: "already used", as the keys are gone and the server has the first request; the command says to ask for a new link.
- The same link with other switches while it is being joined by: nothing changes, as the server has the first request; the command's help says to cancel and ask for a new link.
- A kill switch left on by an earlier space whose directory was deleted without `service uninstall`: joining may not get out. Nothing leaks; `thinkpol rollback` clears it.

## Done when
In the lab, on a network with loss and delay: a machine with nothing but the binary and a link joins, shows the same code as the admin's side, and reaches another machine by name after the approval. The same after the service, the server or both restarted in between. Declined, expired and already used links each say so.

## Log
- 2026-12-24 created in backlog
- 2026-12-24 docs: the owner's two switches (overlay, tunnel); the machine sends its details by itself
- 2026-12-24 backlog → in-progress — owner: agent-join, branch: tp-362-join (on top of tp-039-place, whose contract is ready)
- 2026-12-25 whoever may use the local API (root and its group) may join and cancel. A `config.json` that doesn't fit the link's transport or the `-tunnel` switch is refused and never changed. After joining the machine is connected, and connect-on-boot stays off, as on any device
- 2026-12-25 in-progress → review — reviewed twice, findings answered. The lab proves Linux; macOS and Windows have the unit tests and the linter only, nobody has joined a space on one yet
- 2026-12-25 with TP-363's commands on thinkpol-admin's master, the lab joins a machine with the real programs on both sides (`tpol-admin link new|list|approve|decline`), over udp and reality
- 2026-12-25 review → done — merged; nobody has joined on macOS or Windows yet
