---
id: TP-308
title: "Device status says \"running\", not \"connected\", and shows what answers"
milestone: M3
area: agent
stream: administration
repo: thinkpol-vpn
size: M
depends_on: []
refs: []
owner: ""
branch: ""
---

## Goal
`thinkpol status` on a device no longer says "connected" when nothing answers. The tunnel field says what the local data plane is doing (`running`), and a new `reach` line says whether any neighbour answers.

## Context
- On a device, `thinkpol status` prints `state: connected` next to `health: down: no_link_up`, with no neighbour answering.
- "connected" means only that the local data plane is up (internal/agent/connection.go: connConnected, "its data plane is up"). A user reads it as "connected to the network".
- The owner decided the wording below on 2026-12-05. Priority: normal.

## Scope
1. Rename the status field `state` to `tunnel`, with these values:

   | Today | New |
   |---|---|
   | disconnected | stopped |
   | connecting | starting |
   | connected | running |
   | retrying | retrying (unchanged) |
   | removed | removed (unchanged) |
   | serving (servers) | serving (unchanged) |

   "stopped", not "down": "down" is health's word.
2. Add a `reach` line that says whether anything answers, for example `none (no relay answers)` or `2 of 2 relays, via <name>`. Derive it from the per-link data status already has; no new probing.
3. Text output, JSON, events (internal/agent/events.go) and log messages (internal/agent/dataplane.go "connected"/"disconnected") change together. No aliases or old-name compatibility.
4. Docs: docs/design/api-overview.md, docs/design/api-overview-reference.md, the agent's package docs, and any runbook or doc that quotes the old values (grep for them).
5. Settle and record one open point: health's problem `disconnected` (internal/agent/status.go ProblemDisconnected). Rename it to match (e.g. `stopped`) or keep it, with the reason.

## Out of scope
- The commands `connect` and `disconnect` keep their names.
- New probing or reachability checks beyond what status already knows.

## Acceptance
- [ ] every place that prints, emits or documents the old values uses the new ones; a grep shows none left outside history and this ticket
- [ ] `reach` appears in text and JSON, with tests for none, some and all neighbours answering
- [ ] the JSON field rename is covered by a test, and the change is called out as breaking in this Log at merge
- [ ] the ProblemDisconnected decision is recorded in Notes
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac; `make test` passes on the remote Linux machine

## Notes

## Log
- 2026-12-05 created in backlog (owner decision on status wording)
