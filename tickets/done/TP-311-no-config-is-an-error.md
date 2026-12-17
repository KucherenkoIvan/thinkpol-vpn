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
owner: "tp-311-impl"
branch: "tp-311-no-config"
---

## Goal
A node without `config.json` doesn't start on silent defaults. `thinkpol config init` writes the defaults as a real file, `config check` says what `up` would refuse, and `-no-config` runs on the built-in defaults on purpose.

## Scope
1. `up` without `config.json` exits 78; until then it runs on the flags over the defaults, as TP-310 built it (docs/design/config-revision.md#sources-and-precedence).
2. `thinkpol config init -mode tunnel|network|server`: writes root's 0600 file and refuses to overwrite one; `tunnel` and `network` get both transports; `server` requires `-roles` and `-transports`, and on a bare host (the container check fails) is refused unless `-isolation supervisor` is given. It is the only command that writes `config.json`.
3. `thinkpol config check`: reads the file and the flags as `up` would and exits 78 on what `up` would refuse.
4. `-no-config`: runs on the built-in defaults (`mode: tunnel`, both transports, every preference default); refused if a `config.json` exists.
5. `service install` takes init's flags, passes them to init when there is no file, and is refused without them then.
6. The lab's nodes already start from a written `config.json` (TP-310); what still starts without one, the tests and the device-test kit included, passes `-no-config` or writes one.

## Out of scope
- The file's format and reading: TP-310.
- The file's location and its checks: TP-313.

## Acceptance
- [x] `up` without a file exits 78; with `-no-config` it starts on the defaults; `-no-config` beside an existing file exits 78; tested
- [x] `config init` writes a 0600 file that `config check` accepts, and refuses to overwrite an existing one; tested for each mode
- [x] `config init -mode server` without `-roles` or `-transports` is refused; on a bare host without `-isolation supervisor` it is refused (the container check behind a fake); tested
- [x] `config check` exits 78 on each start refusal of TP-310 and 0 on a good file; tested
- [x] `service install` without a file and without init's flags is refused, and with them writes the file before installing; tested with the injected service runner, no real launchctl or systemctl
- [ ] the lab runs green on this ticket's branch: `make lab-test` passes, with no node started on a missing file but by `-no-config`
- [x] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac; `make test` passes on the remote Linux machine

## Notes
- 2026-12-11: `config init -mode server` lists no roles; `-roles` is required (Q4).
- 2026-12-11: a device gets both transports; a server needs `-roles` and `-transports`, and on a bare host `-isolation supervisor`; `service install` passes them (owner default).
- One release (note, Tickets): C1 to C5 and C10 (TP-310, TP-311, TP-313, TP-314, TP-319) ship together; a binary with half of them reads a mix of the old and the new layout. How master stays green between their merges is the orchestrator's call.

## Log
- 2026-12-11 created in backlog (configuration revision r6, approved by the owner 2026-12-11)
- 2026-12-12 the lab's and tests' start helpers added, so a missing file doesn't break the lab
- 2026-12-17 scope 6 corrected: the lab runs on a written config.json since TP-310 took TP-319 in
- 2026-12-17 backlog → in-progress — owner: tp-311-impl, branch: tp-311-no-config, cut from tp-310-config-json (48a0b508), which is in review, not done: the orchestrator's call, they ship together
- 2026-12-17 built: `config init` (internal/agent/configinit.go), `config check` (up's own upConfig and no more), `-no-config`, a missing file an error in readSettings, the one reader, so `up`, `config check`, `service install`, rollback's next start and the crash trace say the same. Removed: ModeUnknown, knownMode, the map-shows-a-server and not-in-the-map guesses of `service install` and rollback
- 2026-12-17 decisions, the note being silent: init writes every key of the mode that has a default, in the struct's order, and leaves out those without one (interface_name, dns.upstream, egress lists), which up refuses empty; `-transports` is taken for a device too (left out: both); bad init flags exit 78, an existing file 1, a missing state directory 66 (never created); init has no root check of its own, the state directory's trust check decides; `config check` covers the file and the flags, not the keys, the map or the host; flags go over the defaults under `-no-config`, so `-no-config -mode server` still needs roles and transports
- 2026-12-17 decisions, `service install`: with a file there, init's flags are ignored with a warning; a missing file is written only once the node could run on it (keys, map, not a container's server). An update or a rollback of the service needs no code of its own: the binary's `service install` refuses before any stop; tested
- 2026-12-17 a device's service whose config.json is gone keeps no crash trace, so its start error goes nowhere there: `thinkpol config check` says it (PRD S2's rule: only a known device keeps one)
- 2026-12-17 lab: TestEgressThroughAnExit's servers set to no mode start with `-no-config`; TestRelayInAPlainContainer writes its config.json with `config init -mode server` inside the confined container, the real container check and the runbook's command; no container added
- 2026-12-17 mutations, each failing its test, restored: a missing file runs on the defaults (in agent, the CLI and service update); not a ConfigError; -no-config beside a file ignored; `-state` always or never in the error; init: transports flag dropped, false keys left out, durations as Go prints them, the other mode's section kept, 0644, mode not required, roles and transports not required, container check skipped, container check for supervisor too, replacing a file, temp file left, the overwrite hint dropped; check: errors swallowed, its own words; init's missing directory not 66; ServiceMode: file written before the node checks out, never written, unused flags unsaid, a container's server accepted, knownDevice true for a server and for a missing file; rollback's mismatch case off; install: init's flags dropped, the note dropped, Ready's error ignored
- 2026-12-17 checks on 9fe8a8d5 (origin/master 7da5d2d4 is its ancestor): Mac `make lint` 0, `GOOS=linux go vet ./...` 0, `GOOS=windows go vet ./...` 0; `go test ./...` 1, then 0: the first run failed only TestARefusedUnsentBoundIsCountedOnceAndLogged (internal/dataplane/path, untouched here, the chance failure TP-310's log describes), which then passed alone 20 of 20. Remote `make test` 0
- 2026-12-17 full `make lab-test` on 9fe8a8d5: exit 2. The default stream passed in 16m52s, over its 15m budget; the node phase passed (47 packages, 37 of them cached); the long stream, 25m16s, failed only TestNotSentLowatKeepsThroughput (376s). Both happen on master too. NOT JUDGED: 1 (reality / active prober, by design, TP-029). TestRelayInAPlainContainer and TestEgressThroughAnExit, changed here, ran in the default stream. No node failed to start for want of a config.json. The lab box stays open
- 2026-12-17 non-test Go, +419 -167: the new commands, init's writer and the container check for callers +285 -12; node.go, rollback.go, service and the crash trace, the guesses removed, +62 -104; the rest the reader, the flag and comments. Tests +511 -132
- 2026-12-17 in-progress → review (the lab box open, as above)
- 2026-12-17 review round 1 (go-paranoid, go-style, pocket-torvalds) fixed: `config check` runs up's container check (agent.CheckIsolation), so a container's file is checked in its container; `service install` looks for an agent run by hand and at the binary's directory before it writes config.json, and only a failure in a later step leaves the file; `service update -force` whose install failed looks at the agent before it says the node isn't back; init's errors name init's flags; the temp file's name is random; `Installer.Ready` and `ServiceMode` are `Prepare` and `PrepareService`; the missing file's message has `-state` in both halves; the client's "not running" error and root's diag name `sudo thinkpol config check`
- 2026-12-17 the reflection encoder is gone: `omitzero` tags and MarshalJSON on Redial and OffDuration (configinit.go +11 -55, configfile.go +31 -15, the flag names' 4 lines included); durations read 2m0s
- 2026-12-17 NOT DONE, needs the owner: lab/devicetest/safety (settle_darwin.go, surfaces_darwin.go) still advises `thinkpol up -connect=false`, which exits 78 without a config.json. `sudo thinkpol rollback` clears the same (both run clearRouteTable with the guard) and more, but that package is frozen: a change takes a ticket of its own and the owner's approval
- 2026-12-17 accepted: a device whose start is refused for its config.json keeps no crash trace, so the trace of an earlier crash is lost with it (PRD S2: only a known device keeps one)
- 2026-12-17 runbook walked for a device, a server on its host and a relay in a container: the cutover now checks config.json, the keys and the map before the old agent stops, the container's in a throwaway container of the new image; on macOS its state path was under the symlink /var, which every state directory check refuses: /private/var. Only device.json, copied after the stop, isn't checked before it
- 2026-12-17 round 1 mutations, each failing its test, restored: check's container check skipped, asked of a supervisor server too, not a ConfigError; install's agent check and directory check after Prepare; -force: a failed install always "not back", and never; init's flag names; a false key left out, redial off as an object, a default for a duration's value, an empty list written; a temp name shared by all; no `-state` in the second half
- 2026-12-17 checks on 3339a047: Mac `go test ./...` 0, `make lint` 0, `GOOS=linux go vet ./...` 0, `GOOS=windows go vet ./...` 0; remote `make test` 0
- 2026-12-17 lab on 3339a047, the two tests alone: exit 0, TestRelayInAPlainContainer 44s (its `config check` in the confined container too), TestEgressThroughAnExit 79s. The full lab not run again; its box stays open. What follows 3339a047 changes this ticket alone
- 2026-12-17 delta check of round 1 (go-paranoid), fixed by the orchestrator: `config check` refuses a mode the OS can't run (a server on macOS), as up does; the runbook's macOS stop waits for the agent to end, and "Going back" covers a move that stopped before anything moved. `service install` itself doesn't ask the OS: check runs before it in the runbook
- 2026-12-17 left as is: with a service installed but down and an agent run by hand, `service install` with init's flags still writes config.json before it finds that agent; `service update -force` waits its minute and exits 69 when the agent was down before it too; up exits 1, not 78, on a container's server outside one
- 2026-12-17 not done, needs the owner: lab/devicetest/safety (settle_darwin.go, surfaces_darwin.go; hash-frozen) advises `thinkpol up -connect=false`, which needs a config.json now; `sudo thinkpol rollback` clears the same
- 2026-12-17 these three on the Mac: `go test ./...`, `make lint`, `GOOS=linux` and `GOOS=windows go vet ./...` exit 0; mutation (check never asks the OS) fails TestConfigCheckRefusesAModeTheOSCannotRun
- 2026-12-17 owner decisions: `config init` keeps writing every key that has a default; a device whose config.json is missing or refused has no kill switch after a reboot until it is fixed, accepted as documented (RR59, RR18, RR62)
- 2026-12-17 review → done — merged into master on the owner's go, after TP-310. The lab box stays open, unticked: the last full lab was over its time budget and failed only on `TestNotSentLowatKeepsThroughput`, which fails on master too; a full lab of everything merged comes with TP-304. Also open: the device-test kit's advice to run `thinkpol up -connect=false`, a ticket of its own
