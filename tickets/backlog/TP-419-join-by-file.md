---
id: TP-419
title: "A machine joins a space by a file"
milestone: M4
area: control-plane
stream: administration
repo: thinkpol-vpn
size: L
depends_on: [TP-036, TP-417]
refs: [A2, docs/design/control-plane.md#joining]
owner: ""
branch: ""
---

## Goal
A machine gets into a space that has no server it could reach: the admin app makes a file for it, and opening the file with thinkpol is enough.

## Decisions
- Approved by the owner, 2026-12-28.
- Beside *Link* the admin app has *File*. It saves `<name>.tpbundle` and shows a code of four words, which goes to the other person by another way. There is always a code, also for the admin's own machines.
- In the file: the machine's own keys, the space's public keys, the current map, and the lists its rules need. The keys are made for the file and not kept by the admin app.
- The file opens with its code only: four words from a list of 2,048, stretched so that one try takes about a second.
- Making the file puts the machine into the map and sends it, as approving a join request does. Nobody approves afterwards.
- `tpol join <file>` and the apps open it, and the member picks the same switches there as with a link, within what the admin gave.
- A file that is lost or was used twice is worth nothing once the admin removes its machine.

## Won't handle
- A machine that is in a space already: refused, as with a link.
- Telling the admin that a file was opened.

## Done when
In the lab, a space of two computers without any server gets a third one by a file, and it reaches both. A wrong code, a cut file and a file whose machine was removed each say so in a few words. The Mac app and the phone app open the file.

## Log
- 2026-12-28 created in backlog
