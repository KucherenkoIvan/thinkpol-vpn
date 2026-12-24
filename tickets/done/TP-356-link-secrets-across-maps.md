---
id: TP-356
title: "A new map keeps the links it doesn't change"
milestone: M4
area: control-plane/devmap
stream: administration
repo: thinkpol-vpn
size: L
depends_on: []
refs: [A5, docs/design/control-plane.md#the-signed-map]
owner: agent-link-secrets
branch: tp-356-link-secrets
---

## Goal
An admin changes one thing in the network and only that changes. Today every build of a map makes new secrets for every link, so all links drop, and two nodes on different maps can't connect at all. After this, a link that isn't changed stays up through a new map, and nodes on two maps in a row can always talk to each other. That is what lets a map travel through the network itself (TP-037).

## Decisions
- **Secrets are reused** (owner, 2026-12-24), with a limit on how many a node holds and for how long. They stay random: they are not calculated from the signing key, which would make that key open every link ever made.
- The builder remembers them in a private file beside the space's keys (0600, like `space.key`): by the two nodes' ids and the transport, not by names. A server's `reality` listener key is kept there the same way.
- **New keys for a node** make a new id, so all its links get new secrets. A link or node that leaves the spec leaves the file.
- **How long:** a secret older than 30 days is replaced by the next map built. The old one still works for 30 more days, then both ends drop it by themselves, without a new map. If no map is built, the current secrets keep working: a network with nobody at the controls doesn't stop.
- **How many:** a node holds secrets for its own links only, and per link and transport at most two: the current one and the one before it.
- **Both ends have both.** The dialing end tries the new one first and then the old one at the same address, before the link's next transport if the server refused the new one, after the others if it said nothing. If only the listening end had both, a server that was off during the change could never be reached again with the new map.
- `thinkpol dev map rotate` replaces every secret now, whatever its age, with the same 30 days for the old ones. While old ones from an earlier change still run, it refuses and says until when, unless forced: a third secret would cut off whoever is still on the first.

## Won't handle
- A node that is off for longer than the old secret lives can't connect with its old map: it needs the new one by hand.
- The first map built this way changes every link once, so it is still carried to every node by hand. So is the map after the file is lost.
- Two nodes on different maps don't link if the map between them changed the server's address, its `reality` names or which of two servers dials (TP-357 is about addresses).
- `udp` can't tell an unknown secret from a blocked path. Where a dial met silence for 6 s, the link's other addresses and transports go first, and the old secret is tried once they all failed. So a link that prefers `udp` may run over `reality` until both ends have the new map, and one with `udp` alone takes 6 s more to connect. Trying the old secret at once would double the wait of everyone whose `udp` is blocked.
- In the old secret's last minute the dialing end no longer uses it, so that its link can move while the other end still takes it. The listening end drops it up to about 10 s late.
- The file follows the last map built, also one built only to try a smaller spec: what that leaves out gets new secrets when it comes back.
- A node's own copy of an old map file elsewhere on its disk (a backup) isn't hunted down.

## Done when
A device is added to a running network: the links of the others stay up with traffic on them while the new map is applied. A node left on the previous map still connects to nodes on the new one, in both directions, also when that map replaced all secrets. Once the old secrets' time is over, they are refused.

## Notes
- `internal/devmap/plan.go`: `Secrets`, `makeRealityKeys`, `addLinkSecrets`. A running node already keeps links whose endpoints didn't change (`internal/dataplane/path/node.go`, `Update`).
- The map needs an end date on a dialer's endpoint and on an inbound link, and a second inbound entry per peer and transport (`inboundWellFormed` refuses it today). `reality`'s listener has one private key today; for 30 days it needs two.
- A server's root listeners and its workers each read the map: both have to drop an old secret on time.
- Tests can set the dates; nothing waits 30 days.

## Log
- 2026-12-24 created in backlog
- 2026-12-24 backlog → in-progress — owner: agent-link-secrets, branch: tp-356-link-secrets
- 2026-12-24 decided while building: all of a space's secrets have one age and are replaced together, so a dialer's old short id always goes with the server's old key; a link added in between has its first secret for less than 30 days. The map carries the old secret inside the endpoint and the inbound link, not as a second inbound entry: an older reader skips it and only misses the old secret. `-insecure-secrets-seed` and the spec's `lab:` are gone; the labs use the file. The old `reality` key stays in the listener until the next replacement; past the end date no listed short id goes with it.
- 2026-12-24 decided after the reviews: a dial that met silence tries the link's other endpoints before the old secret. Before that, a blocked `udp` cost 12 s instead of 6 s at every start, also with both ends on the same map.
- 2026-12-24 in-progress → review — both reviews answered; lint, unit tests and the full lab pass. Not verified: 30 real days (the tests set the dates), and nodes of the live network, whose binary has to know the old secrets before the first replacement.
- 2026-12-24 review → done — merged to master after v0.4.0; lint, tests and the full lab pass on the merged code. Not on the live network yet
