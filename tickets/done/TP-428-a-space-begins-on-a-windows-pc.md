---
id: TP-428
title: "A space begins on a Windows PC and needs no server"
milestone: M4
area: admin app
stream: administration
repo: thinkpol-admin
size: M
depends_on: [TP-419]
refs: [A2, docs/design/control-plane.md#a-new-space, docs/design/overlay.md#when-the-spaces-servers-cant-be-reached]
needs_human: windows
owner: "claude"
branch: "tp-428-windows-and-home"
---

## Goal
With nothing but a Windows PC the owner starts a space in the admin app, makes a join link and lets a friend in, who finds the PC through public STUN servers and Nostr relays. Today the admin app can't talk to thinkpol on Windows, and the two are switched on only in the spec's file.

## Decisions
- Owner, 2026-12-28: this is how the first test with another person goes.
- The admin app does on Windows what it does on a Mac.
- **Public STUN servers and Nostr relays are switches of the space in the app,** off until its admin turns them on (owner, 2026-12-27). Where a join link needs them, they are offered there.
- That others may connect to this computer still takes a yes in its own `config.json` (owner, 2026-10-18). The app says what to run for it.
- A computer that is in another space can begin one, once TP-426 is in. While it runs another space than the one in the app, the app says to which to switch.

## Won't handle
- Setting up a server over `ssh` from Windows: not tried there.
- Two networks that no way opens between: the machine doesn't get in, and its member sees that nobody answers.
- The first map takes the computer out of the space it runs, at once. The app's README says so, its page doesn't.
- `recovery.key` that `space keygen` writes into another folder has that folder's rights: a stick may have none.
- Two home computers that both have ingress, which only a spec written by hand gives: a map that takes their link away doesn't say that it cuts one off.
- A second join link right after the first is refused for the seconds until this computer has the first one's map.
- A restored space without a server: its other devices have to join again, and the app says which to remove.

## Done when
On a Windows PC with thinkpol installed and an empty folder: a new space with this computer in it, the two switches on, a join link, and a second computer behind another router that asks, is approved and answers a ping, with no line written into a file by hand.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: claude, branch: tp-428-windows-and-home
- 2026-12-28 walked from an empty folder first: what stopped it was the pipe, the browser, rights and locks on Windows, a first map refused without a server, no switches for ingress, STUN and Nostr, a link handed out that nobody could join by, and a second computer whose tunnel had no way out.
- 2026-12-28 `apisocket` is the local API's client part, for the admin app too. `config allow +ingress` adds to the list, as config.json is the machine's and other spaces may need the rest.
- 2026-12-28 in the lab two home computers begin a space, join and ping both ways (`TestASpaceOfTwoHomes`). Under Wine: folders, locks, keys, the commands. Not seen on a real PC yet: who can read the folder, the refusal of a shared folder by `space keygen` (its test skips under Wine), calls over the pipe, the browser opening.
- 2026-12-28 reviewed twice. Fixed: a restored space without a server took no computer; a join link was made before config.json's refusal was known; an earlier map put back ended an open join link silently; rights of a folder in use or of somebody else's were changed.
- 2026-12-28 in-progress → review, with TP-426 merged in. A first map without links still begins a space alone after that.
- 2026-12-28 review → done, merged; the full lab ran on 3d6453e3, this branch joined with the other of TP-427 and TP-428 and master: two tests failed while the machine was overloaded (`TestOutsideTools`: tcpdump dropped packets; `TestLinksStayUpAtProductionTimings/udp`: 2 s without an answer), and both passed three times in a row on the same commit
