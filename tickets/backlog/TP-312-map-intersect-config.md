---
id: TP-312
title: "Map ∩ config: a node runs only what both allow"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-310, TP-316, TP-308]
refs: [docs/design/config-revision.md#map-against-config-d1]
owner: ""
branch: ""
---

## Goal
A node applies the intersection of its signed map and its `config.json`, at start and while running, on devices and in server workers, and reports what it left out. A map can never widen what the machine's own config allows. This replaces TP-183.

## Scope
1. The note's D1 table (docs/design/config-revision.md#map-against-config-d1): endpoints and listeners on unlisted transports skipped (`transport_not_allowed`), unlisted roles not taken (`role_not_allowed`; no routes without `relay`, no exit without `egress`, ingress off without `ingress`), a server part against a non-server `mode` and the reverse refused (`mode_mismatch`).
2. Nothing records what was accepted: recomputed from the config and the map each time either is read. The rest of the map (peers, keys, revocations, chains) is taken as usual.
3. Health problems and log lines name the link, listener or role left out.
4. Server workers enforce it: `WorkerConfig` carries the allowed transports and roles (a new `workerConfigVersion`); the worker's dial registry, listeners, route table and exit follow the same table.
5. From TP-183: a `device` node never answers names as an exit, never listens publicly, never forwards; macOS refuses `mode: server` with "server nodes need Linux"; the lab tests that ran a server section in device mode move to server mode (TP-183's Scope, Lab bullet).
6. Rewrite TP-183's ticket file to point here, and remove docs/design/overlay.md's "planned" on the ceiling.

## Out of scope
- Nodes advertising their config to the controller and the builder refusing a map that asks for more: M4 (TP-034, TP-038).
- The map's `relay` field and spec key: TP-316.

## Acceptance
- [ ] unit tests: each row of the D1 table, each transport and role on its own, with the health problem named
- [ ] lab: a server whose map asks for a role or transport its config doesn't list runs without it, reports it, and still takes the map's other changes (a revoked peer is refused)
- [ ] lab: a running node given a newer map that asks for more reports it and changes nothing else; after a restart it is in the same state, with no accepted set on disk
- [ ] a worker given a `WorkerConfig` without `relay` installs no routes and forwards nothing; one of the old version is refused; tested
- [ ] macOS refuses `mode: server` with the message; tested
- [ ] TP-183's file and overlay.md updated
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac; `make test` and `make lab-test` pass on the remote Linux machine (or on the Mac while the remote can't run the full lab)

## Notes
- 2026-12-11: D1 (owner): map ∩ config at start and while running, reported, no accepted set stored; server workers enforce it.
- 2026-12-11: replaces TP-183's "a mismatch at start brings the node down" and "it saves only what it accepted, so a restart comes back to that"; TP-183's other rules carry over (Scope).
- 2026-12-11: L, after C1 and C7 (owner default).
- Depends on TP-308: TP-312 reports what it left out (health problems) through `thinkpol status`, so it builds on TP-308's renamed `tunnel` field and `reach` line instead of the old `state` output.

## Log
- 2026-12-11 created in backlog (configuration revision r6, approved by the owner 2026-12-11)
