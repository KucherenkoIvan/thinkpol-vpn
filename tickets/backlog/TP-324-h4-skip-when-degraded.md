---
id: TP-324
title: "link health H4: skip_when_degraded"
milestone: M3
area: dataplane/path
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-323]
refs: [docs/design/link-health.md#the-endpoint-rule-and-cooldowns, docs/design/link-health.md#configuration]
owner: ""
branch: ""
---

## Goal
`transports.<name>.skip_when_degraded` (default false) moves a degraded link to an endpoint of another transport, and the skip's cooldown. See the note's endpoint rule and configuration sections.

No behaviour change by default: `skip_when_degraded` is off, so defaults equal today's behaviour.

## Acceptance
- [ ] unit: the skip↔return loop is bounded by the cooldown ladder; tested
- [ ] with `skip_when_degraded` false nothing a test can see changes
- [ ] lab, new: a lossy `reality` endpoint beside a clean `udp` one, where a skip pays off; this lab is the acceptance for turning the skip on anywhere
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac
- [ ] `make test` and the lab (`make lab-test`) pass on the remote Linux machine

## Notes
- 2026-12-12: the link-health note (r6) was approved by the owner.
- 2026-12-11 (owner, Q1): a skip never moves to an endpoint of the carrier's own transport.
- Accepted risk it implements: RR73 (its `skip_when_degraded` part: traffic moves to another kind of connection at most once per cooldown).

## Log
- 2026-12-12 created in backlog (link-health r6, approved by the owner 2026-12-12)
