---
id: TP-325
title: "link health H5: failover modes dial, probe and warm"
milestone: M3
area: dataplane/path
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-324, TP-314]
refs: [docs/design/link-health.md#failover-modes, docs/design/link-health.md#configuration]
owner: ""
branch: ""
---

## Goal
`links.failover` (`dial`, `probe`, `warm`), the member's `failover` preference and its ceiling; `probe` rounds (other transports only, not during a move); the `warm` backup's upkeep, its takeover on a death before the rule, and the old carrier kept as backup. See the note's failover modes section.

No behaviour change by default: `dial` is the default and is today's behaviour.

## Acceptance
- [ ] unit: each mode's rows and the ceiling's table are tested
- [ ] lab, new: `warm` fails over with no dial, with two endpoints on the carrier's transport
- [ ] lab, new: `probe` rounds are spread and skip the carrier's transport
- [ ] lab, new: the idle matrix with a `warm` backup beside an idle link passes
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac
- [ ] `make test` and the lab (`make lab-test`) pass on the remote Linux machine

## Notes
- 2026-12-12: the link-health note (r6) was approved by the owner.
- 2026-12-11 (owner, Q3): the member's `failover` preference defaults to `links.failover`.
- Accepted risks it implements: RR74 (a `warm` backup is a second visible connection), RR71 (`probe` dials while the carrier is healthy).

## Log
- 2026-12-12 created in backlog (link-health r6, approved by the owner 2026-12-12)
