---
id: TP-301
title: "Investigate route-table re-applies on devices"
milestone: M3
area: platform/routes
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [docs/design/routing.md#route-table]
owner: ""
branch: ""
---

## Goal
Know why devices re-apply their route table several times a minute, whether each re-apply is harmless, and fix it if it isn't. Investigation first: findings, then a proposed fix.

## Scope
- Read the darwin and linux route-watching and re-apply code. Answer: what triggers a re-apply; whether a re-apply that changes nothing is truly a no-op (no route removed and re-added, no window where packets are lost); whether the counts point to a loop.
- Propose a fix if one is needed.
- Add a counter or log line that names what triggered each re-apply, if there isn't one.
- A lab test that churns unrelated interfaces and routes.

## Out of scope
- The link throughput ceiling: TP-299.

## Acceptance
- [ ] the findings in Notes, with file:line for each trigger and for the re-apply path
- [ ] each re-apply's trigger shows up in a counter or log line
- [ ] a lab test churns unrelated interfaces and routes and asserts that no overlay route is removed and no packet is lost

## Context
Measured on 2026-12-01. Cause unknown.

- A macOS device beside another VPN that has an exit node: `route table: … re-applied 42 times` in 28 minutes.
- A Linux device with no other VPN, on a host that also runs Docker containers that come and go: the count went 183 → 309 → 533 over about 100 minutes, roughly 3–6 a minute.

## Notes
- TP-299's scope also asks the darwin re-apply question; whichever ticket answers it first records the answer, and the other links to it.

## Log
- 2026-12-01 created in backlog
