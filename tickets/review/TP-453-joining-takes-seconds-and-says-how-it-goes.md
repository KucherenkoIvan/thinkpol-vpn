---
id: TP-453
title: "Joining takes seconds and says how it goes"
milestone: M5
area: agent/joining
stream: core
repo: thinkpol-vpn
size: L
depends_on: []
refs: [docs/design/control-plane.md#a-device-joins-by-a-link, docs/design/overlay.md#when-the-spaces-servers-cant-be-reached]
owner: "agent-joining"
branch: "tp-453-joining-in-seconds"
---

## Goal
Somebody opens a join link to a home computer, reads six digits, is approved and is in, within seconds, and at every moment the app says what it waits for. Where it can't go on it says why, and there is a way to begin again that leaves nothing behind on either side.

## What happened
- From the approval to a connected device: 60 s, of which the map took 4. The device opens a new p2p link for the question, another for its first map and a third as a node, each found through the public relays anew, and each end waits some ten seconds until it believes that the last one is gone.
- With the map's port blocked the device tried for minutes. Its app said "Approved" the whole time, and the home computer's log showed links that come up and die. The two people removed the device and made another one.
- A change of the map reached the device 16 and 22 s after it was published.
- The digits took "about as long" as the rest.
- The app offered the tunnel and stood on it, though the space has no way out and the approved device has none in its section. After a switch to LAN the choice was gone.

## Decisions
- One p2p link carries the question, the first map and the node, where nothing speaks against it. If something does, make the waits between them short instead.
- Measure first, on a network with delay and loss: opened link to digits, approval to connected, published to applied. Aim for 10, 5 and 5 s.
- The joining's state says which step it is at and what the last try failed with, in the local API and in `tpol join`. The desktop app and the phone show it in a few words, no sentences.
- "Stop joining" ends it for good at any moment, and opening another link takes the place of the one before.
- A join link stays with the first machine that used it, also once that one stopped joining: it alone can open it again, until it opens another or begins a space (decided 2026-12-29).
- An ask or its answer that is lost over p2p goes again after 1 s, not with the link's next check.
- **A device runs what its section gives it.** Asked for the tunnel and approved without it, it is in LAN mode, and the app offers no tunnel. One that gets it later can pick it.

## Won't handle
- Two networks that no way opens between. The app says so after a while and goes on trying.
- "Stop joining" while the home computer can't be reached, or after the approval: its request, or the device, stays there until the admin declines or removes it.
- After a restart between approval and map the two ends meet anew, some seconds slower.
- A space's servers over `udp` and `reality` tell a new map in their old rhythm. One that is handed in is found at once, though, and a device asks for it after 0.6 to 3 s instead of 2 to 10, whatever the link.
- Taking a request back, and the approval that goes ahead of a closing link, are one message each. Lost, the first leaves the request with the admin. The second then takes 11 s instead of 3: the machine tries the last way in vain and meets the home computer anew. Repeating it would need an answer to wait for.
- Another machine that opens the same link before the approval takes over the place's one p2p link. The first one notices after some ten seconds and connects again, so its approval takes some 17 s.

## Done when
In the lab, joining at a home computer behind a router, with delay and loss: the three times above, before and after. With the map's port blocked the app says that the map doesn't come, and it goes on by itself once the port is open. A device approved without the tunnel starts in LAN mode.

## Notes
Measured by `TestJoiningAtAHomeComputerTakesSeconds`: a home computer behind a router without port mapping, 40 ms away, with the lab's loss.

| | Aim | Before | After |
|---|---|---|---|
| Opened link to digits | 10 s | 19.9 s | 4.8 s |
| Approval to connected | 5 s | 58.4 s | 3.3 s |
| Published to applied | 5 s | 11.8 s | 2.6 s |

Where it went, before:

- **15 s three times** (the question again after the approval, the first map, the node), and once before the digits: p2p waits that long for a tunnel through the space before it asks at the meeting place, also where there can't be one.
- **2.7 s each time** for the meeting itself, of which 1.2 s at each end wait for a router that answers.
- **Up to 5 s at each end** until a map that was handed in is found: only the poll of the map file looks. 5 s more at the home computer until it listens for a new place or node.
- **5 to 14 s** until a link's next probe tells the new version, and 2 to 10 s drawn before the device asks for it.

## Log
- 2026-12-29 created in backlog, from the first test with another person: two Windows PCs in two homes, a space without a server
- 2026-12-29 backlog → in-progress — owner: agent-joining, branch: tp-453-joining-in-seconds
- 2026-12-29 in-progress → review — owner: agent-joining. Repos besides this one: thinkpol-tray and thinkpol-android, the same branch name
- 2026-12-29 after the review: a lost ask or answer cost some 10 s over p2p, and a withdrawn join request left its place to anybody with the link; both fixed
- 2026-12-29 merged; in review until two real computers in two homes joined with it
