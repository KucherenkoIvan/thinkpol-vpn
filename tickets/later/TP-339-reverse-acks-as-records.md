---
id: TP-339
title: "The reverse direction's inner acks as records"
milestone: M4
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: S
depends_on: [TP-338]
refs: [RR93, RR65]
owner: ""
branch: ""
---

## Goal
Decide and, if worth it, build how `reality` hides the inner TCP's acks in the direction opposite a bulk transfer. Each ack goes out as a record of its own, one per one or two segments, where a browser's download sends a few WINDOW_UPDATE records per megabyte: a TCP-in-TCP tell (RR93) that was there before TP-304 and that coalescing narrows by only about a third.

## Scope
- Measure the reverse direction's records per MB against the browser reference TP-338 builds.
- Propose a fix in a short design note for the owner (for example, a transport-side shape for small records under one-way load), then build it once approved.

## Out of scope
- A batching window or any added delay at the writer: stays refused (docs/design/transports.md).

## Acceptance
- [ ] the reverse direction's records per MB measured against the browser's, the numbers in Notes
- [ ] a design note approved by the owner, or the owner's decision to keep RR93 as accepted
- [ ] RR93 updated (narrowed or its decision recorded)
- [ ] `go test ./...`, `make lint`, `GOOS=linux go vet ./...` and `GOOS=windows go vet ./...` pass

## Notes
- 2026-12-13 (owner): filed after M3 from TP-304's question 7, with a residual row of its own.

## Log
- 2026-12-13 created in backlog (TP-304 question 7, owner 2026-12-13)
- 2026-12-28 backlog → later — on hold (owner)
