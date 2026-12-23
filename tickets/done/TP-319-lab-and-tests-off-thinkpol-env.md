---
id: TP-319
title: "Lab and tests off THINKPOL_* settings"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-310, TP-311]
refs: [docs/design/config-revision.md#decided-the-owner-2026-12-11]
owner: ""
branch: ""
---

## Goal
The lab, the tests and the device-test kit set node settings through flags or a written `config.json`, and in the same change the node stops reading `THINKPOL_*` settings and `up` refuses them, so the lab never runs against a refusal of what it still sets. Test switches are renamed `THINKPOL_LAB_*`.

## Scope
1. lab/settings_test.go, cmd/thinkpol/up_test.go, internal/agent/node_test.go and the device-test kit move off `THINKPOL_MODE`, `THINKPOL_LINK_MTU`, `THINKPOL_MAP_POLL` and the rest (docs/design/config-revision.md#no-migration).
2. A faster map poll for the lab becomes `THINKPOL_LAB_MAP_POLL`.
3. `THINKPOL_TEST_*` and `THINKPOL_TP305_MEASURE` become `THINKPOL_LAB_*`.
4. **The refusal** (moved from TP-310): the node reads no `THINKPOL_*` setting variable; `up` exits 78 on any `THINKPOL_*` variable but `THINKPOL_LAB*`, naming the flag or key to use; `THINKPOL_CONNECT_ON_BOOT` keeps its own message. `THINKPOL_API_SOCKET` is dropped for `up` and the clients (docs/design/config-revision.md#sources-and-precedence).

## Out of scope
- `config.json` and its flags: TP-310; `-no-config` and the missing-file error: TP-311.

## Acceptance
- [ ] a grep finds no `THINKPOL_*` setting variable outside `THINKPOL_LAB*` in the lab, the tests and the kit
- [ ] the lab's map poll still runs fast through `THINKPOL_LAB_MAP_POLL`
- [ ] a `THINKPOL_*` variable other than `THINKPOL_LAB*` exits 78 naming its replacement; `THINKPOL_LAB_X` is not refused; tested
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac; `make test` and `make lab-test` pass on the remote Linux machine (or on the Mac while the remote can't run the full lab)

## Notes
- 2026-12-11: the lab move is its own ticket, M, after C1 and C2 (owner default).
- One release (note, Tickets): C1 to C5 and C10 (TP-310, TP-311, TP-313, TP-314, TP-319) ship together; a binary with half of them reads a mix of the old and the new layout. How master stays green between their merges is the orchestrator's call.

## Log
- 2026-12-11 created in backlog (configuration revision r6, approved by the owner 2026-12-11)
- 2026-12-12 the `THINKPOL_*` refusal moved here from TP-310 (owner approved), in the same change as the lab move
- 2026-12-17 folded into TP-310 (owner, 2026-12-13)
- 2026-12-17 backlog → done — closed as folded into TP-310, merged into master on the owner's go. Its boxes stay unticked here: TP-310's acceptance covers the first two and the checks. The third wasn't built, by the owner's decision of 2026-12-13: a `THINKPOL_*` variable is ignored, not refused. TP-310's lab box stays open until the full lab that comes with TP-304
