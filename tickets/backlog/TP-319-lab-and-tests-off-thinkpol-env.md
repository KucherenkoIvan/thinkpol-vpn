---
id: TP-319
title: "Lab and tests off THINKPOL_* settings"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-310, TP-311]
refs: [docs/design/config-revision.md#no-migration]
owner: ""
branch: ""
---

## Goal
The lab, the tests and the device-test kit set node settings through flags or a written `config.json`, since `up` refuses `THINKPOL_*` settings. Test switches are renamed `THINKPOL_LAB_*`.

## Scope
1. lab/settings_test.go, cmd/thinkpol/up_test.go, internal/agent/node_test.go and the device-test kit move off `THINKPOL_MODE`, `THINKPOL_LINK_MTU`, `THINKPOL_MAP_POLL` and the rest (docs/design/config-revision.md#no-migration).
2. A faster map poll for the lab becomes `THINKPOL_LAB_MAP_POLL`.
3. `THINKPOL_TEST_*` and `THINKPOL_TP305_MEASURE` become `THINKPOL_LAB_*`.

## Out of scope
- The refusal itself: TP-310.

## Acceptance
- [ ] a grep finds no `THINKPOL_*` setting variable outside `THINKPOL_LAB*` in the lab, the tests and the kit
- [ ] the lab's map poll still runs fast through `THINKPOL_LAB_MAP_POLL`
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac; `make test` and `make lab-test` pass on the remote Linux machine (or on the Mac while the remote can't run the full lab)

## Notes
- 2026-12-11: the lab move is its own ticket, M, after C1 and C2 (owner default).
- One release (note, Tickets): C1 to C5 and C10 (TP-310, TP-311, TP-313, TP-314, TP-319) ship together; a binary with half of them reads a mix of the old and the new layout. How master stays green between their merges is the orchestrator's call.

## Log
- 2026-12-11 created in backlog (configuration revision r6, approved by the owner 2026-12-11)
