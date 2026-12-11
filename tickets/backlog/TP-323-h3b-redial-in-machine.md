---
id: TP-323
title: "link health H3b: redial in the machine, the trial judge removed"
milestone: M3
area: dataplane/path
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-322]
refs: [docs/design/link-health.md#health-and-cores-reactions, docs/design/link-health.md#configuration, docs/design/link-health.md#risks]
owner: ""
branch: ""
---

## Goal
Redial runs as rows N6–N12 with the 30 s keep; the trial judge, path's meter and its `ResendReader` use go; `reality` gets its relative windows; `transports.<name>.redial` acts per transport, with counters per neighbour and transport, kept across edits. See the note's health and configuration sections.

Behaviour change (note, Summary, H3b): a redial keeps the old link only for the 30 s keep and never hands back for loss; a slow lossy link that never reads `degraded` redials up to `max_attempts_h` (4) an hour, against about 1 an hour today; redial counters survive a map edit that keeps the neighbour. Everything else keeps today's defaults.

## Acceptance
- [ ] unit: the redial limits, the failure rule and the counters across an edit are tested
- [ ] TestALossyConnectionMovesToACleanOne still passes
- [ ] TestUniformLossDoesNotChurn is rewritten to the new bound (at most `max_attempts_h` redials an hour) and passes
- [ ] `transports.udp.redial` acts for `udp` links only; `reality`'s and `udp`'s counters are separate; tested
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac
- [ ] `make test` and the lab (`make lab-test`) pass on the remote Linux machine

## Notes
- 2026-12-12: the link-health note (r6) was approved by the owner.
- 2026-12-11 (owner): redial without the judge accepted, with no `unknown` health state and no hand-back for loss.
- Accepted risk it implements: RR73 (redials without the judge, on by default for `reality`).

## Log
- 2026-12-12 created in backlog (link-health r6, approved by the owner 2026-12-12)
