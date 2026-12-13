---
id: TP-320
title: "link health H1: links report health and diagnostics"
milestone: M3
area: dataplane/path
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [docs/design/link-health.md#health-and-cores-reactions, docs/design/link-health.md#the-plugin-interface, docs/design/link-health.md#status-and-diagnostics]
owner: "tp-320-impl"
branch: "tp-320-link-health-h1"
---

## Goal
Links get `Health()` (`healthy`, `degraded`, `down`, with a short reason) and `Diag()`. `reality` keeps its own loss windows and reports `degraded: loss` (absolute rule only); path's redial starts on `degraded`, while path keeps its meter, its `ResendReader` and the trial judge for now. Status gains `health`, `health_reason` and `diag` (`resent_share`, `unsent_bound`). `Health()` is pulled on dialed links only. See the note's plugin interface, health and status sections.

No behaviour change: defaults equal today's behaviour. Until TP-310 lands, `reality` takes today's `redial_loss_threshold` from the agent; after it, its `options` (note, Tickets).

## Acceptance
- [ ] TP-303's unit tests and labs pass unchanged, TestALossyConnectionMovesToACleanOne and TestUniformLossDoesNotChurn included
- [ ] `reality`'s loss windows are tested inside the plugin: it reports `degraded: loss` past the absolute threshold and `healthy` below it
- [ ] status shows `health`, `health_reason` and `diag` (`resent_share`, `unsent_bound`) for a dialed link; `Health()` is never pulled on an accepted link; tested
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac
- [ ] `make test` and the lab (`make lab-test`) pass on the remote Linux machine

## Notes
- 2026-12-12: the link-health note (r6) was approved by the owner.
- 2026-12-11 (owner): redial without the judge is accepted, with no `unknown` health state; H1 still keeps the judge, H3b removes it.
- Accepted risk it starts: RR75 (core trusts a plugin's `down`; the built-in transports report no `down` yet).

## Log
- 2026-12-12 created in backlog (link-health r6, approved by the owner 2026-12-12)
- 2026-12-13 backlog → in-progress — owner: tp-320-impl, branch: tp-320-link-health-h1
