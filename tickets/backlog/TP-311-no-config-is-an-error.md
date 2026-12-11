---
id: TP-311
title: "No config is an error: config init, config check and -no-config"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: S
depends_on: [TP-310]
refs: [docs/design/config-revision.md#sources-and-precedence]
owner: ""
branch: ""
---

## Goal
A node without `config.json` doesn't start on silent defaults. `thinkpol config init` writes the defaults as a real file, `config check` says what `up` would refuse, and `-no-config` runs on the built-in defaults on purpose.

## Scope
1. `up` without `config.json` exits 78 (docs/design/config-revision.md#sources-and-precedence).
2. `thinkpol config init -mode tunnel|network|server`: writes root's 0600 file and refuses to overwrite one; `tunnel` and `network` get both transports; `server` requires `-roles` and `-transports`, and on a bare host (the container check fails) is refused unless `-isolation supervisor` is given. It is the only command that writes `config.json`.
3. `thinkpol config check`: reads the file and the flags as `up` would and exits 78 on what `up` would refuse.
4. `-no-config`: runs on the built-in defaults (`mode: tunnel`, both transports, every preference default); refused if a `config.json` exists.
5. `service install` takes init's flags, passes them to init when there is no file, and is refused without them then.
6. The lab's and the tests' node start helpers pass `-no-config` (or write a `config.json`), so the lab stays green once a missing file is an error.

## Out of scope
- The file's format and reading: TP-310.
- The file's location and its checks: TP-313.

## Acceptance
- [ ] `up` without a file exits 78; with `-no-config` it starts on the defaults; `-no-config` beside an existing file exits 78; tested
- [ ] `config init` writes a 0600 file that `config check` accepts, and refuses to overwrite an existing one; tested for each mode
- [ ] `config init -mode server` without `-roles` or `-transports` is refused; on a bare host without `-isolation supervisor` it is refused (the container check behind a fake); tested
- [ ] `config check` exits 78 on each start refusal of TP-310 and 0 on a good file; tested
- [ ] `service install` without a file and without init's flags is refused, and with them writes the file before installing; tested with the injected service runner, no real launchctl or systemctl
- [ ] the lab runs green on this ticket's branch: `make lab-test` passes, with the node start helpers on `-no-config` or a written file
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac; `make test` passes on the remote Linux machine

## Notes
- 2026-12-11: `config init -mode server` lists no roles; `-roles` is required (Q4).
- 2026-12-11: a device gets both transports; a server needs `-roles` and `-transports`, and on a bare host `-isolation supervisor`; `service install` passes them (owner default).
- One release (note, Tickets): C1 to C5 and C10 (TP-310, TP-311, TP-313, TP-314, TP-319) ship together; a binary with half of them reads a mix of the old and the new layout. How master stays green between their merges is the orchestrator's call.

## Log
- 2026-12-11 created in backlog (configuration revision r6, approved by the owner 2026-12-11)
- 2026-12-12 the lab's and tests' start helpers added, so a missing file doesn't break the lab
