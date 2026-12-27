---
id: TP-401
title: "A machine that couldn't be asked for a p2p link is asked again soon"
milestone: M5
area: transports
stream: transports
repo: thinkpol-vpn
size: S
depends_on: [TP-381, TP-383]
refs: [docs/design/overlay.md#p2p-links-hole-punching]
owner: "author-tp-401"
branch: "tp-401-ask-again-sooner"
---

## Goal
After every failed try, `p2p` waits twice as long before the next, up to half an hour. That is right where the two routers don't let a way open: more tries won't help. It is wrong where the other machine couldn't even be asked, because it was off, asleep or still had the space's old map: it is ready a moment later, and the link comes up to half an hour late. Seen on 2026-12-27: a machine got its new map 16 minutes after the first question, and the link came another 16 minutes later. The traffic went by a server meanwhile.

## Decisions
- By the tunnel, a question that got no answer, or a refusal, is asked again after 1 minute, then every 2 minutes at most. The question goes over a link that is up already, so it costs little and shows nothing to an observer.
- An answered question whose addresses lead nowhere waits as today: 1 minute, doubled up to 30.
- The other couriers wait as today: their servers belong to others.
- No new setting. `link_redial_interval_ms` still limits all of it on a phone.

## Won't handle
- The far end telling this one that it is ready now.
- A pair whose link goes by another endpoint meanwhile: the path layer dials an endpoint that keeps failing only every 5 minutes or so, so the `p2p` link comes that much later. Two devices, which have only `p2p`, are dialed every few seconds.
- A question that gets no answer between answered ones that lead nowhere: the doubled wait goes on from 2 minutes, not from where it was. A few tries more; that end may be on another network by then.
- A router that loses the request to close a port and gives them without an end: each question may leave one open there, as each try did before.
- An answer that this machine can't check, since its system won't list its own networks, counts as none: asked again every 2 minutes at most.

## Done when
A test has the far end refuse for an hour and then take the question: the link is up within 2 minutes and a dial's time. A test where the addresses lead nowhere still sees the doubled waits. The package's doc.go ("Bounds") says both.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress — owner: author-tp-401, branch: tp-401-ask-again-sooner; TP-383 is still open: the dependency was only about the same files
- 2026-12-27 added on the orchestrator's word: a listener's log lines have its transport and address, no longer its key, which has the settings in it, a private key or password included
- 2026-12-27 in-progress → review — both reviews answered; not tried on real machines
- 2026-12-27 review → done — merged to master
