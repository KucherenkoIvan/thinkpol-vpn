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
owner: ""
branch: ""
---

## Goal
Whoever gets a link pastes it into `tpol join`, reads out six digits, and is connected once the admin approves. No files are copied by hand.

## Decisions
- The design is [A device joins by a link](../../docs/design/control-plane.md#a-device-joins-by-a-link) (owner, 2026-12-24).
- The service does the joining, through the local API; `tpol join <link>` shows its progress and may be closed. The tray app will use the same calls.
- With the request go this machine's wishes: `-name` (its own hostname unless given), its system, and whether all its traffic goes into the tunnel or only what is for the space's machines, as its `config.json` says.
- The service runs without a space until then, and says so in the status.
- The first map is taken only inside the tunnel, and only if the signing key from the link signed it.
- Keys are made on this machine and never leave it.

## Won't handle
- A machine that is already in a space: refused, with the way to leave it.
- A link opened by a click: with the tray app (TP-050).
- Servers: later.

## Done when
In the lab, on a network with loss and delay: a machine with nothing but the binary and a link joins, shows the same code as the admin's side, and reaches another machine by name after the approval. The same after the service, the server or both restarted in between. Declined, expired and already used links each say so.

## Log
- 2026-12-24 created in backlog
