---
id: TP-313
title: "Four places: config, space, preferences and cache, each with its checks"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-310]
refs: [docs/design/config-revision.md#summary, docs/design/config-revision.md#locations, docs/design/config-revision.md#the-space-directory-nodekey-spacepub-mapbin]
owner: ""
branch: ""
---

## Goal
The one state directory splits into the note's four places (config, the space directory, preferences, the device cache), each wiped for its own reason, each held to the trusted-directory checks.

## Scope
1. Flags `-config`, `-data`, `-cache`, and `-map` defaulting to `<data>/space/map.bin`; the per-OS paths of the note's Locations table (docs/design/config-revision.md#locations).
2. The checks for each place: owner root (or the node's user), writable by no one else, no symlinks, parents checked; files 0600, directories 0700; group- or world-readable `config.json`, `node.key`, `preferences.pb`, `space/` and its files, the cache and its blobs refused (exit 78 naming the path).
3. `crash-trace` in `<data>/`: the agent chmods it to 0600 at start and refuses it only if the chmod fails.
4. The cache for devices only; a server's seeds in `space/seeds/` (docs/design/config-revision.md#the-space-directory-nodekey-spacepub-mapbin). `space.key`/`recovery.key` in `<data>/` or `space/` refused; unexpected names reported; `OwnMapUnused` compares `-map` with `<data>/space/map.bin`.
5. `service install`, `rollback` and the crash trace's device check read `mode` from `config.json` at the default `-config` path; `knownMode` and `UnknownMapShowsServer` go.
6. `rules.local` no longer read.

## Out of scope
- The preferences file's contents: TP-314.
- Windows ACLs: M5.

## Acceptance
- [ ] each place's checks refuse a wrong owner, a group-writable directory, a symlink and a group-readable file, naming the path; table test against a temporary tree
- [ ] a 0644 crash trace is fixed to 0600 at start; one whose chmod fails is refused; tested with an injected chmod
- [ ] a server starts with no cache directory and reads seeds from `space/seeds/`; tested
- [ ] `space.key` in `space/` is refused at start; tested
- [ ] `service install`, `rollback` and the crash-trace check read `mode` from the file; `knownMode` and `UnknownMapShowsServer` are gone; tested
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac; `make test` and `make lab-test` pass on the remote Linux machine (or on the Mac while the remote can't run the full lab)

## Notes
- 2026-12-11: D2 (owner): `crash-trace` lives in the data directory beside `preferences.pb`, not in a log directory.
- 2026-12-11: servers don't cache to disk; seeds in `space/seeds/`; only devices have `blobs/` (Q6).
- 2026-12-11: the macOS and Windows locations are approved; Windows ACLs with M5 (Q7).
- 2026-12-11: files 0600, directories 0700, group- or world-readable state refused; the crash trace is chmodded, refused only if that fails (owner default, r6).
- One release (note, Tickets): C1 to C5 and C10 (TP-310, TP-311, TP-313, TP-314, TP-319) ship together; a binary with half of them reads a mix of the old and the new layout. How master stays green between their merges is the orchestrator's call.

## Log
- 2026-12-11 created in backlog (configuration revision r6, approved by the owner 2026-12-11)
