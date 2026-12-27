---
id: TP-387
title: "A picked transport is tried at once, and the app says when it doesn't answer"
milestone: M5
area: dataplane/path, agent, thinkpol-tray
stream: clients
repo: thinkpol-vpn
size: S
depends_on: []
refs: [D3, docs/design/desktop-client.md#the-desktop-app]
owner: agent-pick
branch: tp-387-a-pick-moves-now
---

## Goal
A member whose link fell back from `reality` to `udp` picks `reality`, and nothing happens. The space's order already has `reality` first, so the pick changes no order, `path.Update` keeps the dial loop, and `reality` stays left alone for up to five minutes after its last failure. The app shows the pick beside the other transport's name without a word about it.

## Decisions
- A pick is tried at once, whatever failed before and whenever the endpoint was dialed last. "Automatic" does the same with the space's order.
- The link in use carries on until the picked one was answered.
- When the picked one doesn't answer, the others carry on as today, and it is tried again as today (owner, 2026-12-27: others take over).
- The app says beside the link in use that the picked one doesn't answer.

## Won't handle
- The six seconds a dial may take: on a network with several seconds of delay `reality`, which needs more round trips than `udp`, doesn't come up.
- A pick for a server within ten seconds of its link's last move, by a pick or by itself: the link moved away from closes at once instead of at the end of those ten seconds, and the packets still on their way over it are lost.
- The picked link dies later: the app says "no answer" for the seconds until it is back, also when it was only the network that changed.
- A transport of a program with a long name: the app's line may be cut off at its end.

## Done when
With the link on `udp` after `reality` failed a few times, picking `reality` moves it there within a second once `reality` answers again, with no packet lost on the way. While it doesn't, the app shows the transport in use and that the picked one doesn't answer.

## Log
- 2026-12-27 created in in-progress, found on a real device; owner: agent-pick, branch: tp-387-a-pick-moves-now
- 2026-12-27 built: a pick, whether or not it changes the order, starts the dial loops over and hands them the link in use, so a pick that changes the order is make before break too. A map change reconnects as before. The app gives a pick ten seconds before it says that nothing answers
- 2026-12-27 in-progress → review: reviewed by two, their findings answered. Not seen on a real Mac: the app against a service with this change
- 2026-12-27 review → done: merged, with the app's part in thinkpol-tray
