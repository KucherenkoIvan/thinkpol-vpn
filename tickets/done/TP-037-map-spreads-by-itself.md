---
id: TP-037
title: "A new map spreads by itself"
milestone: M4
area: netmap
stream: administration
repo: thinkpol-vpn
size: L
depends_on: []
refs: [A5, docs/design/control-plane.md#the-signed-map]
owner: agent-map-spreads
branch: tp-037-map-spreads
---

## Goal
The admin puts a new map on any one machine of the network, and every other machine has it about a minute later. Today the file is copied to each machine by hand.

## Decisions
- **No timer of its own** (owner, 2026-12-24: another timer is another tell). The check messages links already send at random moments carry the sender's map version, always, so their size never tells of a change. A link with traffic both ways sends none; after a node has taken a new map, each such link sends one, at a random moment within the same range as an idle link's.
- **Only a difference starts a transfer.** The device opens it, to the server's port for lists (4717) on the overlay, and the side with the newer map sends it. Devices listen on nothing, as today.
- **Both ways,** because servers often aren't WireGuard peers of each other: devices carry a map from one server to the next. A device that took a new map offers it to every server it has as a peer, those behind another server too.
- **Under the space's own authentication** (owner, 2026-12-24): a server sends its map to, and takes one from, only the WireGuard peers in the map it runs, inside the space's tunnel. Anyone else is closed without an answer. On a shared server each space's worker does this for its own space only.
- **Checked, then saved.** A map is saved only if it is signed by the space, newer than the one in use, and readable by this build. It replaces `map.bin` in one step, and the file watcher takes it from there, as if it had been copied by hand.
- A server's worker can't write the node's files: it hands the map to the supervisor, which checks it itself before saving it.
- The map's format doesn't change (owner, 2026-12-24): everybody gets the whole file. Measured: 66 KB for 8 nodes, 264 KB for 30, once per node and change.

## Won't handle
- A server that is no device's WireGuard peer, only passed through: it still gets the file by hand.
- A server reached only through another one that was down while the map spread, once every device has restarted or reconnected since: it tells the devices nothing, and asking every silent peer at each connect would show. It gets the file by hand, or the next map.
- A map that keeps none of the old link secrets (the build says so), or changes the address of a machine's only server: that machine can't link to those on the new map, and gets it by hand.
- A machine none of whose servers can be reached any more (TP-358).
- A removed machine isn't told: it can't connect any more.
- A node whose map file can't be written keeps its map, says so, and doesn't fetch the same one again and again.
- The check messages change on the wire, so all nodes are updated together.

## Done when
With two servers that aren't peers of each other and three devices, a new map put on one device reaches all the others, over links with delay and loss. A machine that isn't in the map, one that was removed, and one of another space on the same server get nothing and can hand in nothing. An idle link sends as many messages as before, all of one size.

## Notes
- `internal/dataplane/path/frame.go` (probe, reply), `internal/dataplane/blobs` (the service on port 4717), `internal/agent/mapfollower.go`, `watch.go`, `state.go`, `servespace.go`, `internal/agent/ipc`.
- A map this build can't read must not be saved: a running node refuses it, but the next start would fail on it.
- RR46 (rollback through the disk) says "until nodes write the maps they take".
- For TP-044: nothing here fetches binaries.
- For TP-038: a new machine still needs its first map from whoever sets it up; `thinkpol up` refuses to start without one.
- For TP-040: a guest space's maps come to its own worker the same way.

## Log
- 2026-10-10 created in backlog
- 2026-10-11 docs (TP-011 review): notes on a MapSource seam, one follower for both modes, persisting maps, first boot
- 2026-10-12 docs (TP-017): notes from blob distribution
- 2026-10-15 docs (backlog grooming): map follower work points at TP-075; refs fixed
- 2026-10-15 docs (backlog grooming, review fixes): follower semantics live in TP-075 Notes
- 2026-12-24 rewritten after the design with the owner: nodes pass the map on themselves, on the links' own check messages; no push channel from a controller, which gives its map to one machine like anybody else. No longer waits for TP-036.
- 2026-12-24 backlog → in-progress — owner: agent-map-spreads, branch: tp-037-map-spreads
- 2026-12-24 in-progress → review — merged with TP-356, whose builds let a map travel. From the reviews: a device that is busy from its start hears its server's version (the lists' service gets its plan before links come up), a server that was away is offered the map as soon as it tells its old version instead of when the doubled wait ends, and a map that comes second isn't logged as a bad one.
- 2026-12-24 review → done — merged to master after v0.4.0; lint, tests and the full lab pass on the merged code. Not on the live network yet
