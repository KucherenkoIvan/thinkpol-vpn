---
id: TP-436
title: "A transport has a say in whether its link is suspended"
milestone: M5
area: dataplane/path, dataplane/transport, plugins
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-435]
refs: [N2, docs/design/path-liveness.md#idle-and-double-failure, docs/design/link-health.md#the-plugin-interface, docs/design/transports.md#transport-plugins]
owner: agent-suspend-say
branch: tp-436-suspend-say
---

## Goal
The core decides that a quiet link is to be suspended, and the link's transport can answer that it can't be now. Being suspended is a part of a link's life that the transport knows of, not a close like any other.

## Decisions
Owner, 2026-12-29:
- **The core decides and asks, the transport may refuse.** When a link has gone quiet, the core asks its transport whether it can be suspended now. On a no the link stays up and checked as it is, and the core asks again at its next check, if the link is still quiet.
- **Not the other way around:** a transport doesn't watch for traffic. It carries sealed packets and can't tell a member's from WireGuard's own or, in a plugin, from the core's checks; and the screen, the map's word on the link and the packets that wait are known to the core alone.
- **The answer comes at once,** without waiting for anything, as a link's health does: a packet may come at any moment. A plugin says ahead of time that its link can't be suspended, and when it can again.
- **A refusal doesn't keep a phone awake:** it may sleep after the minute it waits today, and the link is dialed anew later, as any link that a machine slept with.
- **The transport is told that it is a suspension and no end,** so that it may keep what makes the next dial cheap.
- **Suspending and suspended are states of a link.** The transport reports what it does (opening, open, suspending, suspended, closed). The core adds what only it knows, whether the far end answers and whether the link was ever used, and keeps the one state that is shown (TP-435).
- **The rule of when a link is suspended and when it wakes moves into the package `decide`,** where the path layer's other decisions are, without locks, timers and sending. When that is doesn't change.
- **A lost goodbye doesn't make a sleeping device look broken** (orchestrator, 2026-12-29). It is sent once today. When it is lost, the far end finds no answer some seconds later and calls the device down. It is sent again while the dialing end waits for the close.

## Won't handle
- `udp`, `reality` and `p2p` always agree. Only a plugin has a reason to refuse today.
- The accepting end's transport isn't asked: the dialing end suspends, and the other closes when it hears so, as today.
- A suspended link isn't checked: whether the far end is still there shows with the next dial or a refresh.
- A packet waits for as long as the slowest dial by any of its peer's first hops may take, also while it waits for a quicker one. It is then late rather than lost, and 128 wait at most.
- When the answer to a goodbye is lost over `udp`, the next goodbye opens a link at the far end for a moment. Nobody is told of it.

## Done when
- On the fake clock: a quiet link whose transport refuses stays up, is asked again, and is suspended once it agrees; a packet that comes between the question and the end isn't lost; a machine that rests doesn't wait for a refusal longer than today.
- A plugin that refuses keeps its link in the lab, and one that then agrees is told that the link is suspended.
- With the first goodbye lost, the far end still says that the link is suspended.
- The conformance suite covers both, and the guide for transport authors says when to refuse and what it costs.

## Log
- 2026-12-29 created in backlog, from the owner's design
- 2026-12-29 a goodbye that gets lost added: TP-435's full lab failed on it once (`TestAQuietDeviceHasNoLink/udp`)
- 2026-12-29 backlog → in-progress — owner: agent-suspend-say, branch: tp-436-suspend-say
- 2026-12-29 the transport reports no list of states: the calls say it already (a dial runs, returns a link, is told of a suspension or closed), and the core's own state is the one shown. The far end answers a goodbye now, so that one that got lost can be told from a closed link
- 2026-12-29 in-progress → review. A plugin's link that refuses stays up and is asked every 2 s; both plugins are told of a suspension; a goodbye goes again until it is answered, 2 s at most. The two reviews' findings are answered. The full lab hasn't run on the last commit
- 2026-12-29 review → done — merged; the full lab passes on the branch's last commit. Two runs before it were red for other reasons: a test that published a map while the last was on its way, which waits now, and a machine that stood still for some seconds (TP-438)
