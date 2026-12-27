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
owner: ""
branch: ""
---

## Goal
When the admin's computer dies or is stolen, the space goes on: with the recovery key and a backup the admin app runs on another computer, and a stolen signing key is worth nothing. Today the recovery key is made, but no node accepts what it signs.

## Decisions
- Right after TP-408 (owner, 2026-12-27): until then the app has people save a key that doesn't help.
- The recovery key signs one kind of record, "from key epoch N, the signing key is X", and nodes accept it over the current signing key ([Recovery key](../../docs/design/control-plane.md#the-signed-map)). A record for an epoch below the node's own is refused.
- Backups are encrypted to the recovery key.
- What the admin sees and does, where backups go and how often gets a short design for the owner before this starts.

## Done when
In the lab, an admin app that is gone comes back on another machine from a backup and the recovery key, signs with a new key, and every node follows, one that was off meanwhile too. A map signed with the old key is refused from then on.

## Notes
- The schema has what it takes: `key_epoch` in the header, `RecoveryRecord` and `SignedRecoveryRecord`, `Envelope.recovery_records`. `Verify` and `Accept` in `netmap` refuse them today.
- The owning space of each entry in a device's part of the map (D10) went to TP-040.

## Log
- 2026-10-10 created in backlog
- 2026-10-10 docs (TP-003 review): key epoch and recovery record notes
- 2026-10-12 docs (TP-017): notes from blob distribution
- 2026-10-13 docs (TP-062): note: recovery record for epoch N rejected when the current epoch exceeds N
- 2026-11-07 docs (MVP triage, PRD D10): acceptance for the owning space in the device's part of the map
- 2026-12-27 rewritten: publishing is built (TP-037, TP-042, TP-361); what is left is recovery and backups
