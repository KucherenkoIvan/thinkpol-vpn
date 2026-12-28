---
id: TP-036
title: "A lost admin app doesn't mean a lost space"
milestone: M4
area: admin app, netmap
stream: administration
repo: thinkpol-admin
size: L
depends_on: [TP-408]
refs: [A11, docs/design/control-plane.md#the-signed-map]
owner: "agent-recovery"
branch: "tp-036-recovery"
---

## Goal
When the admin's computer dies or is stolen, the space goes on: with the recovery key and a backup the admin app runs on another computer, and a stolen signing key is worth nothing. Today the recovery key is made, but no node accepts what it signs.

## Decisions
- Right after TP-408 (owner, 2026-12-27): until then the app has people save a key that doesn't help.
- The recovery key signs one kind of record, "from key epoch N, the signing key is X", and nodes accept it over the current signing key ([Recovery key](../../docs/design/control-plane.md#the-signed-map)). A record for an epoch below the node's own is refused.
- Backups are encrypted to the recovery key.
- **Backups go into one folder the admin picks,** nowhere else (owner, 2026-12-28): no copy on the space's servers. The app writes one after every Publish and every approved machine and keeps the last ten. Without a folder, or when it can't be reached, a mark beside the space's name says so.
- Every restore makes a new signing key, also when the old computer only died: one path, always the same.
- `Check` tries the typed recovery key on the newest backup.
- A restore puts the new computer in as a node and marks the old one for removal, which the admin can take back. Publish then brings the map to one node over SSH.

## Won't handle
- A node that joined after the map the backup is of isn't in the restored space: it has to join again. So does a machine whose link was open or that was asked in and hadn't come.
- Restored from a backup older than 30 days with links' secrets replaced since, a server and a device may have no secret in common. The device needs the map by hand.
- A thief's map that removed a node or gave it other links may keep it from hearing of the restore's map: by hand as well (RR47).
- The recovery key can't be replaced. Who has it and a node to reach has the space.
- Nobody signs a backup (RR110).
- A restore is cut off half way by a crash: start with an empty folder. One that fails cleans up itself.
- The app doesn't know that the computer it is restored on is the old one: that is marked for removal too, and Publish refuses until it is taken back.
- The new computer needs its own SSH access to a machine that the space's app set up. In a space without one, a server gets the map by hand.
- Lists that the spec names by an absolute path aren't in a backup.
- An older thinkpol refuses every map of a restored space, and a server that got one doesn't start again: update the nodes first (the README says so).
- `thinkpol status` names no key epoch. After a thief signed a map of a far later version, the app may count a server that still runs it as up to date until it takes the restore's map.
- A restore by a clock that is behind an earlier restore's makes a map that the nodes refuse: set the clock and restore again.
- In a restored space with a server the app didn't set up, a first Publish that reached no machine and an edit after it end in "set up … here first": take the edit back, publish, and make it again.
- A drive that hangs without an error holds up the app's end.

## Done when
In the lab, an admin app that is gone comes back on another machine from a backup and the recovery key, signs with a new key, and every node follows, one that was off meanwhile too. A map signed with the old key is refused from then on.

## Notes
- The owning space of each entry in a device's part of the map (D10) went to TP-040.

## Log
- 2026-10-10 created in backlog
- 2026-10-10 docs (TP-003 review): key epoch and recovery record notes
- 2026-10-12 docs (TP-017): notes from blob distribution
- 2026-10-13 docs (TP-062): note: recovery record for epoch N rejected when the current epoch exceeds N
- 2026-11-07 docs (MVP triage, PRD D10): acceptance for the owning space in the device's part of the map
- 2026-12-27 rewritten: publishing is built (TP-037, TP-042, TP-361); what is left is recovery and backups
- 2026-12-28 the owner's answers: a folder only
- 2026-12-28 backlog → in-progress — owner: agent-recovery, branch: tp-036-recovery (in thinkpol-admin too)
- 2026-12-28 in-progress → review — both halves, here and in thinkpol-admin (branch `tp-036-recovery` there). Docs: control-plane.md, glossary, RR47 rewritten, RR110 added. Not verified: a real iCloud Drive and macOS's question about it, a drive pulled out while a backup is written, any browser but Chrome, an admin computer with Windows
- 2026-12-28 review → done — merged, with thinkpol-admin. A full lab passed on the code merged with TP-414
