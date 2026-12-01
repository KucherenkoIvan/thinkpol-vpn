---
id: TP-298
title: "`thinkpol service update`: replace the installed binary, wait, roll back"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: M
needs_human: macos
depends_on: []
refs: [D2, A9]
owner: agent-tp298
branch: tp-298-service-update
---

## Goal
An operator who set up a small mesh (a Mac, a Linux host, a relay) updates each node's installed binary with one command, as root: `thinkpol service update <new binary>`. It checks the new binary runs on this host, keeps the installed one as the previous, installs and restarts, waits until the agent is back in the state it was in, and puts the previous back on its own when it isn't. `thinkpol service update -rollback` swaps back to the previous. Today an update is `<new> service install` over the running service, with no check that the new agent comes up and no way back.

## Scope
1. `thinkpol service update <path>` (root, macOS and Linux):
   - refuses unless a service is installed; runs `<new> version` with a timeout and refuses a binary that doesn't run, is for another platform, or is the installed binary itself (same version and build) unless `-force`;
   - keeps the installed binary as the previous one, at a fixed path beside it, root's, with the installed one's mode, replacing an older previous;
   - installs the new one as `service install` does (the rename; the definition rewritten only if it differs) and restarts the agent;
   - waits, bounded, until the local API answers and the agent is back in its state from before (connected if it was; a server serving with its workers ready); if not, puts the previous binary back, restarts, and exits non-zero saying what failed and that it rolled back.
2. `thinkpol service update -rollback`: puts the previous back the same way, with the same wait, keeping the replaced one as the new previous, so it toggles.
3. `thinkpol status` shows the running agent's version; the update prints old → new.
4. It never touches node.json, the state directory, device.json, the map or keys.
5. Docs: the CLI reference, the runbook's binary update rewritten around the command, docs/design/configuration.md for the new path; a relay in a container is updated by replacing its image (one line).

## Out of scope
- Signed updates over the network, downloading: TP-044.
- Updating a relay's container image: TP-297's section.
- Windows (TP-047).

## Acceptance
- [x] the refusals: not root, no service installed, a binary that doesn't run, one for another platform, the installed binary itself (unless `-force`), `-rollback` with no previous
- [x] keep the previous, install, restart, wait, roll back on failure
- [x] `-rollback` toggles between the installed and the previous binary, with the same wait
- [x] tests with the service manager and the agent faked: a new binary that won't start, one that starts but never connects, one that works
- [x] a lab test on Linux under systemd (or Notes say why the lab can't run it)
- [x] `thinkpol status` shows the agent's version; the update prints old → new
- [x] docs: the CLI reference, the runbook's binary update, configuration.md's paths
- [x] `make lint`, `make test` pass
- [ ] device: on a Mac and on a Linux host, an update to a newer build and a `-rollback`, recorded at the owner's next mesh update

## Notes
**The command as built** (`internal/agent/service/update.go`, `cmd/thinkpol/service_update.go`):
- `thinkpol service update [-force] [-wait d] <binary>` and `thinkpol service update -rollback [-wait d]`, as root.
- Paths: the previous binary is `/usr/local/bin/thinkpol.previous` (root's, the installed binary's mode). While an update runs, the binary being installed is copied to `/usr/local/bin/.thinkpol.update` (root's 0755, so what is checked is what runs) and the installed one to `/usr/local/bin/.thinkpol.kept`; both are removed when it ends, and an update killed midway leaves them for the next to write over. Listed in api-overview.md's service files; configuration.md says an update changes no setting.
- Each binary installs itself: the update runs the staged binary's own `service install` (no `SUDO_USER`, so no one is added to the group), and a rollback the kept or previous binary's. So the definition written is always the one of the version that runs under it, whichever binary runs the update. It is `service install` unchanged: the rename, the definition replaced atomically.
- Refusals, before anything changes: no definition or no regular `/usr/local/bin/thinkpol` (or its directory others can change); a binary whose `version` fails within 10 s ("doesn't run here"), prints something other than `thinkpol <v> <go> <os>/<arch>`, names another platform than the installed binary's `version` (this process's GOOS/GOARCH when the installed one doesn't answer), or is byte for byte the installed binary (`-force` installs it again). "Same version and build" is read as the same bytes: two builds of one version (a `-dirty` rebuild) are allowed and print `(another build)`. `-rollback` refuses with no previous, a previous that doesn't run, or one that is the installed binary.
- The wait: `-wait`, default 60 s (`UpdateWait`), polling every 500 ms, the agent back for 3 s running (`UpdateSettle`, so one that dies right after it is up isn't taken). Measured in the lab: an update over a connected device took 5.4 to 5.8 s end to end, 3 s of it the settle; a rollback 5.6 to 6.1 s; a failed update with `-wait 10s` 15.5 s including the rollback. A failing start is retried by the manager every 5 s, so 60 s is about ten starts.
- "Back as it was", read through the local API before and after: the same mode; a device disconnected if it was, connected if it was, connected or connecting if it was connecting; a server serving if it was, every space whose worker was ready ready again; the agent reporting the new binary's version (an agent too old to report one is taken for any). An agent that didn't answer before is waited on only until it answers, and the update says so.
- On failure the kept binary's `service install` runs, with the same wait, the previous stays as it was, and it exits 1 saying what failed and "rolled back" (or that putting it back failed too). The failures are told, not wrapped, so the agent's `service_down` doesn't make it 69 (seen in the first lab run). Other exits: not root 77, a missing binary 66, bad arguments 64.
- Status: the local API's `Status` has `agent_version` (field 20, the agent's `thinkpol version`), in every response and in diag's status; `thinkpol status` prints it as a `version:` line. **Differs from the brief:** `thinkpol version` is unchanged: it prints the binary you run; the installed binary's version is the running agent's, which `status` shows (and the update prints old → new). Making `version` dial the local API would slow it and make the version check the update runs on a new binary talk to the agent.
- Never touched: node.json, device.json, the state directory, the map, the keys.

**Gaps:** two updates run at once as root share the staging paths (no lock between them). launchd is tested with the fake launchctl only; the real one is the device box.

**Device checklist** (the owner's next mesh update; on a Mac and on a Linux host, the service installed and connected):
1. Build a newer binary and copy it to the node.
2. `sudo thinkpol service update ./thinkpol` (from a binary older than TP-298, run the new one's: `sudo ./thinkpol service update ./thinkpol`). Expect `update: <old> → <new>`, then `update done`, exit 0; `thinkpol status` shows `version: <new>` and the state it had.
3. `sudo thinkpol service update -rollback`. Expect `rollback: <new> → <old>`, `rollback done`, exit 0; `thinkpol status` shows `version: <old>`.
4. Record the output in this ticket's Notes.

**Lab:** `TestServiceUnderSystemd`'s binary-update step is now `service update`: another build over the connected agent (back connected, the replaced binary kept, 755 root), a build whose agent never starts (`-wait 10s`: exit 1, rolled back, connected again, the previous unchanged), `-rollback` (the binaries swap, no staging file left), and alice's `status` showing the version. The root-only exit row (a missing binary, 66) runs in a lab node.

## Log
- 2026-12-01 filed in backlog
- 2026-12-01 backlog → in-progress — owner: agent-tp298, branch: tp-298-service-update
- 2026-12-01 implemented: `service update` and `-rollback` (internal/agent/service/update.go), `agent_version` in the status, docs (api-overview-reference.md, api-overview.md, configuration.md, the runbook's binary update, the service package doc)
- 2026-12-01 mutations, each failing its test and restored: unit (update_test.go): the connection check off, the settle off, the rollback's install skipped, the kept binary not made the previous, the same-binary refusal off, the platform refusal off, the version line's check loosened, the previous overwritten by a failed update, the version check off, the staged copy not removed, the platform fallback dropped, the workers' check off, the mode check off (survived first; killed after a row with the same connection), an unknown before-state not taken as back, the rollback's same-binary refusal off, the installed check off, the wait skipped, the failure wrapped instead of told; localapi: `agent_version` not set, the `version:` line not rendered, diag's status without it; cmd: a missing binary not an input error (killed in a lab node, as root); lab: the rollback's install skipped (TestServiceUnderSystemd fails)
- 2026-12-01 checks: Mac `make lint` 0, `GOOS=linux go vet ./...` 0, `go test` of service, localapi, cmd/thinkpol 0; Linux `make test` 0 (the first run failed once in internal/dataplane/path TestMidChainRelayFailsOverOnItsOwnLinks under load, untouched here, passed -count=3 alone and on the rerun); lab `make lab-gotest PKG=./lab RUN=^TestServiceUnderSystemd$` 0, `make lab-gotest PKG=./cmd/thinkpol RUN=^TestEveryCommandExitsBySysexits$` 0
- 2026-12-01 not verified here: launchd for real (faked launchctl only) and a real update on a Mac and a Linux host: the device box
- 2026-12-01 in-progress → review — every box but the device one checked; the device box waits on the owner's next mesh update (needs_human: macos)
- 2026-12-01 review → in-progress — round-1 fixes (B1–B2, S1–S8, N1–N3), owner: agent-tp298, branch: tp-298-service-update
