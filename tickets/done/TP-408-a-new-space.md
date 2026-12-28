---
id: TP-408
title: "A space begins in the admin app"
milestone: M4
area: admin app, localapi
stream: administration
repo: thinkpol-admin
size: L
depends_on: [TP-038, TP-385]
refs: [A1, A11, docs/design/control-plane.md#a-new-space]
owner: agent-new-space
branch: tp-408-new-space
---

## Goal
Someone with an empty folder and a rented machine gets a working network without leaving the canvas. Today a space starts with a file written by hand and key files copied around.

## Decisions
- The design is [A new space](../../docs/design/control-plane.md#a-new-space) (owner, 2026-12-27).
- The two calls of the local API are refused on a machine that is in a space already, as joining is.
- The computer the app runs on takes its mode and the kill switch as a machine that joins by a link does.
- Nothing the admin did is lost when the app closes half way: it opens again where it was. The recovery key is the exception: it is made anew until it was saved or printed.
- Branches of the same name here and in thinkpol-admin.
- No step is kept: what a new space lacks is read from its folder each time. A folder with only a part of a space (a key file without the others, a database of another space) is refused in a few words, and nothing in it changes.
- The public half of the recovery key and the signing key are written together, and only after OK. OK names the space it is about, so a key saved before the app was closed can't pass for the new one.
- The first map goes to the machines over SSH first and to this computer last. Cut off half way the page says "Not sent", and Send goes on.
- This computer takes LAN and Tunnel only, Tunnel on beforehand. Its keys wait in the join record; a join link and such keys replace each other.
- A first map needs this computer in it, linked to a node, and every server of it set up here: nobody else could bring it to them.

## Won't handle
- An existing space's admin app moving to another computer: TP-036.
- Picking another folder on the page: a browser can't, so it is the argument of `tpol-admin serve`.
- The recovery key as a QR code: nothing reads one.
- Whether the browser really saved or printed: it doesn't tell, so a print that was called off counts. The key stays on the page until OK.
- The program ending between the space's two key files, which are written one right after the other: the folder is refused then, as one with a part of a space. Nothing is in it yet, so an empty folder is as good.
- Whether Safari saves the recovery key's file: the page's tests run in Chromium.

## Done when
In the lab, from an empty folder and one bare machine to a device whose internet traffic leaves by that machine, with the app and nothing else. The recovery key is in no file the app keeps.

## Log
- 2026-12-27 created in backlog: the first half of the design the owner approved, split from TP-038
- 2026-12-28 backlog → in-progress (owner: agent-new-space, branch: tp-408-new-space, the same in thinkpol-admin)
- 2026-12-28 in-progress → review. `TestASpaceBeginsInTheAdminApp` does all of "Done when" in the lab. Reviewed by two; fixed: a database of the app as it was, with a machine in it, didn't open; Save took its file away while a browser might still read it; a build cut off before `map.bin` was never sent; this computer couldn't be added again after thinkpol was installed anew. An existing space whose app sees a thinkpol in no space offers "This computer" too: that is how one that lost its keys comes back. Not checked: Safari, and a Mac as the admin's computer
- 2026-12-28 review → done: merged. Lint, tests and the full lab pass on the merged tree, in thinkpol-admin lint and tests
