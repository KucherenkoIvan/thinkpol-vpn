---
id: TP-310
title: "config.json: one file with sections and its flags"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [docs/design/config-revision.md#configjson, docs/design/config-revision.md#sources-and-precedence]
owner: ""
branch: ""
---

## Goal
The node reads its settings from one strict `config.json` with sections, and every key has a flag generated from the same struct, so the file, the flags and the defaults can't drift apart. No `THINKPOL_*` setting variable is read any more.

## Scope
1. The struct and its flags from one set of tags: flag names are the key path in kebab-case; list flags are comma-separated (docs/design/config-revision.md#sources-and-precedence).
2. Every key of the note's config.json table (docs/design/config-revision.md#configjson): sections, types, defaults and bounds; `mode` `tunnel`/`network`/`server`, required in a file; `server.isolation` `supervisor`/`container`, `container` the default; the parked `redial_*` keys flat at the top level, unchanged.
3. Strict reading as `node.json` today: an unknown key, a duplicate, a null, a wrong type, an empty file, or a section of the other mode exits 78 naming the key.
4. The start refusals: no `transports` listed, a server with no role, `device.defaults.kill_switch: true` in `network` mode.
5. Only the list flags grant: a sub-key flag of a transport or role that neither the file nor `-transports` / `-server.roles` lists exits 78.
6. `up` exits 78 on any `THINKPOL_*` variable but `THINKPOL_LAB*`, naming the flag or key to use; `THINKPOL_CONNECT_ON_BOOT` keeps its own message. `THINKPOL_API_SOCKET` is dropped for `up` and the clients.

## Out of scope
- Where the file lives and the `-config`/`-data`/`-cache` flags: TP-313.
- `config init`, `config check`, `-no-config` and exit 78 without a file: TP-311.
- Moving the lab and the tests off `THINKPOL_*`: TP-319.
- Enforcing the transport and role allowlists against the map: TP-312.

## Acceptance
- [ ] every key in the note's table parses with its default, its bounds and its flag; a test walks the struct and fails if a key has no flag or a flag no key
- [ ] an unknown key, a duplicate, a null, a wrong type, an empty file and a section of the other mode each exit 78 naming the key; table test
- [ ] no `transports`, a server with no role, and `kill_switch: true` in `network` mode each exit 78; tested
- [ ] a sub-key flag of an unlisted transport or role exits 78; the same flag with the entry listed is accepted; tested
- [ ] a `THINKPOL_*` variable other than `THINKPOL_LAB*` exits 78 naming its replacement; `THINKPOL_LAB_X` is not refused; tested
- [ ] precedence flag > file > default holds for a scalar and a list key; tested
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac; `make test` passes on the remote Linux machine

## Notes
- 2026-12-11: no backwards compatibility: no aliases, no old names read (owner, Q2, Q5).
- 2026-12-11: `mode` is required in a file (Q3).
- 2026-12-11: only the list flags grant; a sub-key flag of an unlisted entry exits 78 (owner default).
- 2026-12-11: the redial keys stay as they are until the link-health review (parked).
- One release (note, Tickets): C1 to C5 and C10 (TP-310, TP-311, TP-313, TP-314, TP-319) ship together; a binary with half of them reads a mix of the old and the new layout. How master stays green between their merges is the orchestrator's call.

## Log
- 2026-12-11 created in backlog (configuration revision r6, approved by the owner 2026-12-11)
