---
id: TP-359
title: "Suspended links: an idle link closes and comes back with the first packet"
milestone: M5
area: dataplane/path, agent
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-396]
refs: [N2, RR65, RR95, docs/design/path-liveness.md#idle-and-double-failure, docs/design/overlay.md#p2p-links-hole-punching]
owner: ""
branch: ""
---

## Goal
A machine that has nothing to say has no link. A phone sleeps within seconds of its screen going off: today the far end gets no answers, takes the link for dead and closes it, the phone dials again and again, and what its apps send in between is dropped (measured over an evening: no link for 18 of 54 minutes with the screen off, 233 s at a stretch). An idle `reality` link of a computer sends one equal-size record each way every 13 s for hours, which no website does.

After this, such a link is **suspended**: it says goodbye and closes, nobody looks for it, and the first packet dials and waits for it.

## Decisions
- The owner, 2026-12-24 (the request) and 2026-12-28 ("build it").
- **It grows out of "Links on demand"** ([`path`](../../internal/dataplane/path/doc.go)), which direct links between two machines without ingress are already. Here the dialing end decides for itself, for all its links, whoever the far end is.
- **Quiet for 75 s suspends a link** (nginx's keep-alive), **10 s while the machine rests** (a phone with its screen off: whoever runs the agent says so). Traffic is a WireGuard message with a packet in it, for any peer behind the neighbor.
- **The first packet dials all first hops of its peer at once and waits**, in a short queue, until one is up or the dials have failed. WireGuard's own retries are 5 s apart, too long for a page.
- **The accepting end closes the connection** when it gets the notice, as a site does; the dialing end waits for that a moment.
- **Suspended isn't dead:** no failover, no redial, no health problem at either end. The status says `suspended`.
- **Nothing runs while all links are suspended:** no ticker of `path`, no check, no dial. The monotonic clock stands still while a phone sleeps, so a link or a session may be older than it looks: on waking, what is too old is dropped.
- **Links between nodes that run closed off never suspend.**
- For computers a setting in `config.json`, off by default, which the space's defaults can preset. The owner is asked whether it starts off.

## Won't handle
- **A machine whose links are suspended can't be reached** until it sends something. It learns of a new map then, too.
- Test dials while suspended: each is one more handshake for a censor to count, and its answer is old by the time it is needed.
- Replacing a busy link after a maximum age. Cover records: TP-237.

## Done when
- In the lab, over `reality` and `udp`: an idle device's links close, a capture shows nothing after that, and a page asked for then arrives with the dial's round trips on top and no packet lost. It works with the session expired, with the first of two entry nodes dead, and through a chain.
- The far end's status and health say nothing is wrong.
- A test with a fake clock shows that a node with all links suspended wakes for nothing.

## Notes
- An idle link's checks go on until it is suspended.
- New connections are what this year's reports say a censor counts (more than three TLS handshakes at nearly the same moment to one server name), so a machine that wakes often mustn't dial much more than today.

## Log
- 2026-12-24 created in later, at the owner's request
- 2026-12-28 later → backlog: the owner's go, with the Android client; rewritten
