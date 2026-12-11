---
id: TP-321
title: "link health H2: link timers on the node's injectable clock"
milestone: M3
area: dataplane/path
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-320]
refs: [docs/design/link-health.md#tickets]
owner: ""
branch: ""
---

## Goal
The dial loop and the prefer, redial and settle timers run on the node's injectable clock, so H3a's machine can be tested on a fake clock. No behaviour change: defaults equal today's behaviour.

## Acceptance
- [ ] TP-300's and TP-303's tests run off real time, on the fake clock
- [ ] those tests pass on `-race` reruns (`-count` loop)
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac
- [ ] `make test` and the lab (`make lab-test`) pass on the remote Linux machine

## Notes
- 2026-12-12: the link-health note (r6) was approved by the owner.
- No accepted risk rows: it changes no behaviour.

## Log
- 2026-12-12 created in backlog (link-health r6, approved by the owner 2026-12-12)
