---
id: TP-316
title: "Map sections: new fields, relay explicit, min_reader 2"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [docs/design/config-revision.md#the-space-directory-nodekey-spacepub-mapbin]
owner: tp-316-impl
branch: tp-316-map-sections
---

## Goal
The map's node section carries the r6 fields in one change: a server is a section with `node.server`, roles one to one with `config.json`, addresses with their length, and relaying explicit.

## Scope
1. The note's "Map changes" table (docs/design/config-revision.md#the-space-directory-nodekey-spacepub-mapbin): `kind` dropped (server = `node.server` present, `peer_kind` the same), `address_v4`/`address_v6` with the network's length, `node.server { ingress, relay, egress, listeners }`, `Section.dns`, the renames on the same numbers, old numbers `reserved`.
2. `relay`: a new spec key beside `ingress` and `egress`; the builder refuses a path through a server whose spec lacks `relay: true`; the reader refuses a section with routes but no `relay`.
3. Sections marked `min_reader` 2; `Body.format` stays 1.
4. Builder and reader in one change.

## Out of scope
- Applying the roles against `config.json`: TP-312.
- Which chains a device gets: TP-317.

## Acceptance
- [ ] the builder writes only the new fields; a test decodes a built section and finds none of the reserved numbers
- [ ] a section with routes and no `relay` is refused by the reader; a path through a server without `relay: true` fails the plan; tested
- [ ] the address check: an address outside the overlay network, or a masked network that isn't the overlay's, is refused; tested
- [ ] an older reader refuses a `min_reader` 2 section; tested
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac; `make test` and `make lab-test` pass on the remote Linux machine (or on the Mac while the remote can't run the full lab)

## Notes
- 2026-12-11: one change, no two-step map rollout (Q2, Q5).
- 2026-12-11: relaying is explicit, no longer implied for a server (r6).
- 2026-12-13: **do not deploy a map built from this branch to a running mesh.** Every section is `min_reader` 2: nodes on older binaries refuse it and keep their last map, revocations included. Devices and servers update first; a map from this builder ships only after them.
- 2026-12-13: the Go types keep their names (`NodeSettings.Kind`, `IPv4`/`IPv4Network`, `Name`, `Section.SpaceName`, `Inbound`, `Rules`, `Presets`); only the wire changed. `Kind` is derived from `node.server` presence, an address and its masked network from `address_v4`/`address_v6`, the names from `Section.dns`. New: `NodeSettings.AllowRelay`. `InboundLink.peer_kind` became `peer_server` (an empty message, present for a server), field 8; field 2 reserved.
- 2026-12-13: the reader now checks the node's overlay addresses (was builder-only): a masked network that isn't an overlay network is refused, and so is an address outside the network the builder was given. The agent doesn't act on `AllowRelay` yet; applying the roles is TP-312.

## Log
- 2026-12-11 created in backlog (configuration revision r6, approved by the owner 2026-12-11)
- 2026-12-13 backlog → in-progress — owner: tp-316-impl, branch: tp-316-map-sections
