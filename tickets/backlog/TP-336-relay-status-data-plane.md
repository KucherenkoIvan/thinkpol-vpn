---
id: TP-336
title: "Servers report their per-link data plane in status"
milestone: M3
area: agent
stream: administration
repo: thinkpol-vpn
size: S
depends_on: []
refs: [docs/design/api-overview-reference.md#status]
owner: ""
branch: ""
---

## Goal
A node in server mode (a relay) reports the same per-link `data_plane` in `thinkpol status` as a device does, in text and in JSON. Today a server's `status --json` has `data_plane: null`, so its links' `unsent_bound` (TP-305), the `path.unsent_bound_refused` counter and the per-link drop counters (TP-302) can't be read on a relay. A script reading `refused` from a relay got 0 because the field was missing, not because nothing was refused.

## Context
- The agent's report keeps only a device's in-process engine (internal/agent/status.go: `report.engine`, "a device's running engine"). A server runs each space's engine in a worker process (internal/agent/servespace.go), so `statusWith` skips the data plane (internal/agent/status.go:339, `if p.engine != nil`) and `Status.DataPlane` stays nil; the local API then leaves `data_plane` null (internal/agent/localapi/convert.go:39).

## Scope
- A server's status carries its workers' data-plane report, with the same fields a device shows: peers, neighbours and their links (with `unsent_bound`), counters.
- No new fields and no new probing: report what the engines already know.

## Out of scope
- Device-only parts of `data_plane` that have no meaning on a server stay as they are on a device (zero or null per the JSON convention).

## Acceptance
- [ ] a unit test on a server-mode status with links shows the per-link fields and the `path.unsent_bound_refused` counter, in text and JSON
- [ ] a lab check shows a relay's status with `unsent_bound` for its links
- [ ] `go test ./...`, `make lint` and `GOOS=windows go vet ./...` pass
- [ ] docs that describe status fields (docs/design/api-overview-reference.md, the localapi package doc) are updated where they say or imply the data plane is a device's only

## Notes
- Found during the 2026-12-02 mesh update; the owner asked to file it 2026-12-13.
- No dependency on TP-308: TP-308 changes how a device's connection state is named and adds `reach`; this changes where a server's data plane comes from. Both touch internal/agent/status.go, but in different parts, so neither order avoids a real conflict.

## Log
- 2026-12-13 created in backlog (owner asked to file the relay status gap)
