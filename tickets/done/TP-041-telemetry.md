---
id: TP-041
title: "Servers tell the admin app which links are broken"
milestone: M4
area: blobs, agent
stream: administration
repo: thinkpol-vpn
size: L
depends_on: [TP-063, TP-359]
refs: [S2, S3, S4, A8]
owner: agent-tp-041
branch: tp-041-reports
---

## Goal
The admin app learns how the machines are doing that its admin isn't at. Today it sees only the links of the machine it runs on: if two servers lose each other, nothing shows.

## Decisions
- Owner, 2026-12-28: how things are now, and of the past only the small buffer the PRD has (S3).
- **Who reports:** nodes with ingress, relay or egress on. A phone's or a laptop's links are seen from the other end.
- **How:** the app's node already keeps one question open at each server ("tell me when something changes"). The answer, today the map version and who waits to join, also holds the server's links and what is wrong with the server itself.
- **When:** a link goes up or down, or a problem begins or ends. A few hundred bytes, 5 to 30 s later at random, several changes together. Delay and speed only while somebody looks at them, every 10 s.
- **The buffer:** the same changes of the last minutes, in memory only, bounded in size and age, each sealed to the app's key as it is recorded, the oldest dropped first. A restart loses them.
- **Who can read it:** the app alone, everything is sealed to its key.
- **Never in it:** public addresses, visited sites, names. Machines appear by their ids. A worker answers for its own space only.
- Nothing to install or switch on: the map says it.

## Won't handle
- 24 hours of history in the app.
- A link between two devices, unless the app runs on one of them.
- Reading a server's log from the app: later.
- A problem that nothing announces, such as an egress interface that went down: the server notices it at its next look, up to 10 s later, and the 5 to 30 s count from there.
- A link that is suspended, or whose far end left the map, makes no record: the newest may still say "up". The app has the map, and a record made for now has the truth.
- A map that takes the app's key away: until it restarts, a server still hands out the sealed records it has.
- Old records on a server that nobody asks go with the next one, not at 15 minutes. They stay sealed, and under 64 KiB.
- A link closed because the machine changed networks has no reason of its own until a dial fails.
- A server and an app's device of different versions: neither reads the other's news until both are updated.
- Any member may ask a server and so learns when something changed, not what (RR111). A question with "now" costs the server one sealed record.

## Done when
In the lab, a link between two servers is cut and the app's node knows it within 30 s of the server noticing, plus the way there, and after its own absence of some minutes it gets what happened meanwhile. Another member who asks gets bytes it can't open. A server's memory holds no readable record.

## Notes
- `blobs.Service`'s request "TPW" and `ServerNews` are the open question; `SealedRequest` seals to the app's key already.
- What the app shows is TP-416.

## Log
- 2026-10-10 created in backlog
- 2026-10-11 docs (TP-010 review): notes from the shared listener
- 2026-10-12 docs (TP-017): notes from blob distribution
- 2026-12-28 rewritten after the owner's answers: now, and a small buffer
- 2026-12-28 backlog → in-progress — owner: agent-tp-041, branch: tp-041-reports
- 2026-12-28 "Done when": the 30 s count from when the server notices the cut
- 2026-12-28 in-progress → review — "Done when" passes in the lab. A server's loop still remembers which neighbors were up or down and which problems it had at its last record, to notice a change; nothing else of the past is readable. Not verified: the app itself, nothing puts the key into a map yet (TP-416)
- 2026-12-28 review → done, merged; the full lab passed on 35201ba7
