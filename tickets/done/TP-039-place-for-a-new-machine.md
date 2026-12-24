---
id: TP-039
title: "A server keeps a place for a machine that is not in the space yet"
milestone: M4
area: netmap
stream: administration
repo: thinkpol-vpn
size: L
depends_on: []
refs: [D7, A1, docs/design/control-plane.md#a-device-joins-by-a-link]
owner: agent-place
branch: tp-039-place
---

## Goal
The admin can give somebody a link instead of three files. This is the server's half and everything both halves share: the place in the map, the link's text, the sealed request, the six-digit code, and the way back to the waiting machine.

## Decisions
- The design is [A device joins by a link](../../docs/design/control-plane.md#a-device-joins-by-a-link) (owner, 2026-12-24).
- A place says in the map what it is, in a field of its own, not by what an ordinary link lacks.
- From a place the server accepts the request and nothing else: no packet is passed on, not even to be dropped later.
- The admin's machine asks each server through the tunnel, on the port that passes maps and lists; the question stays open until there is an answer, so nothing repeats on a timer.
- The local API gets what the admin app needs: wait for requests, hand in a map, and which map each server runs.

## Won't handle
- Any member could fetch the sealed requests. They can't read or remove them.
- A request lost with a server's restart: the waiting machine sends it again.
- A server that only another server links to restarts: nothing tells the admin's device, so it asks again when a neighbor of its own comes up, or with the next map.
- More than two programs watching one server from one device end each other's questions by turns, and each hears later.
- A machine that is connected when its link ends isn't told: the server cuts it off. It knows the end date from its link.
- Over `udp`, a second machine that asks just while the first one connects again can make the first hear "already used", once: they share the place's one link. The admin declines and makes a new link.
- Somebody with the link of an approved machine can draw its sealed traffic for 7 days (RR101).

## Done when
In the lab a place in the map lets a test program with the link leave a request, a second one is told "already used", the admin's machine reads it, and after the next map the first program is told it was approved. With a wrong or expired secret the server answers as its camouflage site.

## Notes
- **First,** pushed alone: the link, the request and the answer as protobuf and code with tests. TP-362 and TP-363 start from them.
- The dialer can't tell an expired link from a wrong clock; one message covers both.

## Log
- 2026-10-10 created in backlog
- 2026-10-10 docs (TP-003 review): invites carry the space id for first-contact trust
- 2026-10-13 docs (TP-062): redemption creates a pending device; approval publishes its section; pending devices expire
- 2026-12-24 rewritten after the joining design with the owner; the joining machine is TP-362, the admin app's half TP-363
- 2026-12-24 backlog → in-progress — owner: agent-place, branch: tp-039-place
- 2026-12-24 the contract is ready: `join` (link, request, answers, code), places in `netmap`, the local API's messages; nothing calls them yet. Design corrected: a declined place stays in the map, marked, until its end date, and a link has about 250 characters
- 2026-12-24 the server's half: a place authenticates in the inbound table as such, the path layer takes only a request from it, the engine keeps and answers it; the admin's device keeps one question open at each server on port 4717; `HandInMap` and `WatchServers` in the local API. Found in the lab: over `udp` a server can restart without its neighbors noticing, so a request and an open question were lost for good; the frame numbers now tell
- 2026-12-25 in-progress → review — built; both reviews answered. Not verified: a whole join with the real joining machine and the admin app (TP-362, TP-363), and nothing here has run on a real network
- 2026-12-25 review → done — merged; the whole join is tested in the lab once TP-362 is in
