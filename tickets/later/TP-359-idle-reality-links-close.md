---
id: TP-359
title: "An idle reality link closes, as a website's connection does"
milestone: later
area: dataplane/transport/reality
stream: transports
repo: thinkpol-vpn
size: L
depends_on: [TP-037]
refs: [RR65, RR95, RR71, docs/design/path-liveness.md#idle-and-double-failure]
owner: ""
branch: ""
---

## Goal
A `reality` link that nobody uses stops standing out. Today it stays open for hours or days and sends nothing but one equal-size record each way about every 13 s: on a real device, 898 exchanges in 3 h 20 min and no other byte. A website closes an idle connection within minutes. After this, such a link closes when idle and comes back with the first packet that needs it.

## Decisions
- The owner's feature request (2026-12-24), kept for later on the same day: "not building this yet". The points below are the assessment's proposal. **A design note comes first, approved by the owner before any code.**
- **The server closes, not the dialer,** and ends the connection the way the camouflage site does. After a fixed idle time per server, the site's own (nginx: 75 s by default), not one drawn at random: a site has one.
- **The dialer dials again with the first packet,** which waits meanwhile. If the first server is slow to answer, the next one is tried too.
- A sleeping link isn't a dead one: no alarm, no failover, no `exit_no_handshake`. The status says that it sleeps.
- **Links between servers stay up.**
- **A device behind a sleeping link can't be reached** until it sends something itself.

## Won't handle
- Test connections while a link sleeps (the request had them after 1 min, 10 min, 1 h, 2 h, 6 h): each is one more TLS handshake for a censor to count, and its answer is old by the time the link is needed.
- Cover records: TP-237.
- Dropping the 512-byte floor: without it the sizes of WireGuard's handshakes and of small packets show again (TP-201).
- `udp` has no connection to close.
- The server's address doesn't belong to the site it shows; the extra dials to that site (RR31).

## Done when
To be settled in the design note. At least: an idle link closes from the server's side after the site's time, a capture shows nothing after that, the next packet brings the link back within a few round trips, and a device marked as always reachable still is.

## Notes
- **Open for the owner:** does a quiet device away from home have to stay reachable? Proposed: no by default, with a switch per device (touches PRD N2).
- **A machine at home that is reached from outside** through a server abroad is reached over its own link to that server. If that link sleeps, only another way in helps: a server at home that keeps the one link that stays up, with paths that go abroad → home server → machine. Probably only a map change; not checked.
- **Replacing a link in use after a maximum age** was in the request too (20–60 min). If built, about an hour: nginx closes a connection after `keepalive_time`, 1 h by default. About one new connection in five was lossy for its whole life on the measured path (path-liveness, "Loss"), so more often costs speed.
- **New connections are what this year's reports say a censor counts** (more than three TLS handshakes at nearly the same moment to one server name); none names a connection's age or an idle rhythm. All of them are outsiders' reconstructions. So this must not dial much more than today.
- The idle rules in path-liveness are the owner's decisions of 2026-11-22; this changes them for sleeping links.
- A sleeping device learns of a new map (TP-037) when it wakes.

## Log
- 2026-12-24 created in later, at the owner's request
