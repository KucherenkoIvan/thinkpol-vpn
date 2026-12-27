---
id: TP-390
title: "A member picks which transports are tried, or turns a server off"
milestone: M5
area: agent, localapi, cmd, thinkpol-tray
stream: clients
repo: thinkpol-vpn
size: M
depends_on: [TP-387]
refs: [docs/design/desktop-client.md#the-desktop-app, docs/design/link-health.md#the-endpoint-rule-and-cooldowns]
owner: agent-link-picker
branch: tp-390-pick-the-transports
---

## Goal
A link that keeps dying, or a transport a member doesn't want on this network, can be ruled out. Today a pick only goes first: the others still take over, and a dead server is dialed for ever.

## Decisions
All the owner's, 2026-12-27; they replace "the picked one goes first and the others still take over" of the same morning.
- Per server a member has **Automatic** (the space's order, as today), **an order of their own**, or **Off**.
- **Their own order** is the one the transports were ticked in, and nothing else is tried, also when none of them answers.
- **Off:** no link to that server and no redials.
- Unticking the last transport of an order is Off.
- Turning off the last server that is on disconnects, and is shown as that. It isn't stored: Connect brings that server back as it was.
- What the admin marks as a fallback only can't be ticked, and is used in Automatic alone.
- A choice that leaves nothing to dial doesn't count: an order none of whose transports the map has any more, or a map that leaves only servers that are off, is Automatic.

## Won't handle
- Switching to an order without the transport in use closes the link at once, instead of when the new one answers.
- The admin's side, links between two devices, and old stored picks: there is no compatibility.
- An order without `udp` also stops asking that server for the device's public address, so a `p2p` link to another one may not open. Its traffic then goes through the servers.
- A server reached over `p2p` alone counts as on. With every other one off, its link opens by the last way or a meeting place (TP-380); in a space that names no Nostr relays, and a day after its last link, it doesn't open until another server is on. The status says that no link is up.
- A link to another device (TP-381) that needs a server that is off for its two ends to meet doesn't come up. Links to devices can't be picked for.
- A server turned off in the same moment as another one, or as a new map takes one away: the choice goes by the status of just before. If none is left on, all count as automatic and the device stays connected.

## Done when
In the command and in the app a member picks an order of their own, Automatic and Off for a server. In the lab a device with the order `udp` stays without that link while `udp` is blocked, though `reality` would work, and one that is Off sends that server nothing.

## Notes
- `TestAPickKeepsALinkOnItsPreviousCredential` (TP-387) failed in 1 run of 15 or so by its own timing, not by the hand-over between dial loops: its wait could run up to 100 ms into the move off the previous credential, it then waited for a second dial, and that one comes only after the link was closed as it should be. It now counts the dials a step earlier.

## Log
- 2026-12-27 created in in-progress; owner: agent-link-picker, branch: tp-390-pick-the-transports
- 2026-12-27 in-progress → review — built in the service, the command and the Mac app, and reviewed once by two reviewers. Fixed after it: in mode network, what only a server that was off leads to went out past the tunnel; its exit was shown as working. The ticket's "list" is called an order, as a list is a set of addresses. `make lint`, `make test` and the lab tests for picks, chains, exits, p2p, the local API and mode network pass on ab9c3e7e; the full lab was not run. The app was tried only against a stand-in of the service
- 2026-12-27 merged with TP-391 to TP-393. The full lab found the new part of the meeting test asking for a node by name in a space without names; the test's space has a name now
