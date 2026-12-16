---
id: TP-322
title: "link health H3a: the neighbour machine, the endpoint rule and cooldowns"
milestone: M3
area: dataplane/path
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-321, TP-310]
refs: [docs/design/link-health.md#the-endpoint-rule-and-cooldowns, docs/design/link-health.md#health-and-cores-reactions]
owner: ""
branch: ""
---

## Goal
The neighbour machine (rows N1–N13); the endpoint rule for death, return and Seeking, with its same-transport exception for returns and skips; per-endpoint cooldowns keyed by full identity; `links.return_after` and return timing; ±25 % on every wait; the carrier kept across map edits. A redial still runs today's judged hand-over as the one move. See the note's endpoint rule and cooldowns section.

Behaviour changes (note, Summary, H3a): a carrier that dies moves to the next endpoint instead of redialing its own first (one extra dial per death); failed returns cool only the endpoint that failed; a redial no longer stops a return under way; cooldowns and the carrier survive a map edit that keeps their endpoint; every wait is spread ±25 %. Everything else keeps today's defaults.

## Acceptance
- [ ] every row of N1–N13 is tested on the fake clock
- [ ] the rule's cases are tested: one endpoint, all cooling, same transport, current
- [ ] A and B on one transport: death moves to B, no return after `return_after`, B's death moves back to A; tested
- [ ] a carrier reported `down` in the middle of a move, a trial or a settle hands back before the other link is retired; one that liveness closed in the same instant counts as a death, not a `down`; a `down` after a long healthy life starts from the shortest wait; tested
- [ ] cooldowns survive an edit that keeps, reorders, drops an endpoint or changes its settings, as the note says; tested
- [ ] lab: TestALinkReturnsToRealityAfterFallingBackToUDP passes, and a lab with a blackholed primary passes
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac
- [ ] `make test` and the lab (`make lab-test`) pass on the remote Linux machine

## Notes
- 2026-12-12: the link-health note (r6) was approved by the owner.
- 2026-12-11 (owner, Q1): returns and skips never move to an endpoint of the carrier's own transport; deaths may.
- 2026-12-11 (owner, Q2): with nothing carrying, cooldowns only order the dials and never hold one back; the give-up waits as today.
- 2026-12-12 (owner): a death moves to the next endpoint, whatever its transport, with no redial of the dead endpoint first; the stranding after a same-transport pick is a known limit.
- Accepted risks it implements: RR76 (a death costs an extra dial), RR71 (return cooldowns, `return_after`).
- 2026-12-17 (TP-320's last review): today's loop gets those three `down` orderings wrong (path/prefer.go: `handOver` and `settle` never pull health; `checkHeld` calls an already closed link `down`; `holdDown` keeps an old backoff). Harmless while no built-in transport reports `down`, so left for this rewrite. No transport may report `down` before this ticket lands.

## Log
- 2026-12-12 created in backlog (link-health r6, approved by the owner 2026-12-12)
- 2026-12-17 three `down` orderings from TP-320's review added to the acceptance
