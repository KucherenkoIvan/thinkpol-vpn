---
id: TP-314
title: "preferences.pb replaces device.json"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-313]
refs: [docs/design/config-revision.md#preferencespb]
owner: ""
branch: ""
---

## Goal
Members' last choices live in a binary protobuf with field presence, written only by the service, falling back to `config.json`'s `device.defaults` and then the built-in default.

## Scope
1. The proto and its fields as in the note's table (docs/design/config-revision.md#preferencespb); an unset field falls back to `device.defaults`, then to the built-in default. `failover` (was `transport_standby`) is stored and validated (`dial`, `probe`, `warm`; unset falls back to `links.failover`; an unknown value reads as `dial`) and has no effect until link-health's failover ticket (H5).
2. Edits on the decoded proto message, never a struct round-trip, so fields an older binary doesn't know survive its rewrite. An unknown `split_tunnel` value is handled as `off`. A file that doesn't decode exits 78.
3. `thinkpol split-tunnel space|off|domestic-direct` and its API replace `thinkpol rules preset`; `split_tunnel` is ignored in `network` mode.
4. `thinkpol diag` prints the file decoded.

## Out of scope
- `allow_lan`'s routing change: TP-309.
- What `failover` does, and its ceiling against `links.failover`: link-health's H5 (docs/design/link-health.md#failover-modes).

## Acceptance
- [ ] each field's fallback order (file, `device.defaults`, built-in; `failover`'s built-in is `links.failover`) is tested
- [ ] `failover` round-trips through the file and an unknown value reads as `dial` (as an unknown `split_tunnel` reads as `off`); setting it changes nothing a test can see; tested
- [ ] a field written by a newer binary survives a rewrite by this one; tested with an unknown field in the encoded bytes
- [ ] an unknown `split_tunnel` value routes as `off`; a corrupt file exits 78; tested
- [ ] `split-tunnel` through the CLI and the API changes the stored choice; `rules preset` is gone
- [ ] `diag` prints the decoded file
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac; `make test` passes on the remote Linux machine

## Notes
- 2026-12-11: edited as a proto message; an unknown `split_tunnel` is `off`; a corrupt file exits 78 (owner default).
- One release (note, Tickets): C1 to C5 and C10 (TP-310, TP-311, TP-313, TP-314, TP-319) ship together; a binary with half of them reads a mix of the old and the new layout. How master stays green between their merges is the orchestrator's call.

## Log
- 2026-12-11 created in backlog (configuration revision r6, approved by the owner 2026-12-11)
- 2026-12-11 amended to link-health r4's configuration shape
- 2026-12-11 amended to link-health r5: `failover` stored and validated here, no effect until H5
