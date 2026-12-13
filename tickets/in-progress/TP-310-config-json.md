---
id: TP-310
title: "config.json: one file with sections and its flags"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: L
depends_on: []
refs: [docs/design/config-revision.md#configjson, docs/design/config-revision.md#sources-and-precedence, docs/design/link-health.md#configuration]
owner: "tp-310-impl"
branch: "tp-310-config-json"
---

## Goal
The node reads its settings from one strict `config.json` with sections, and every key has a flag generated from the same struct, so the file, the flags and the defaults can't drift apart. The `THINKPOL_*` setting variables keep working as today; TP-319 stops reading and refuses them.

## Scope
1. The struct and its flags from one set of tags: flag names are the key path in kebab-case; list flags are comma-separated (docs/design/config-revision.md#sources-and-precedence).
2. Every key of the note's config.json table (docs/design/config-revision.md#configjson): sections, types, defaults and bounds; `mode` `tunnel`/`network`/`server`, required in a file; `server.isolation` `supervisor`/`container`, `container` the default; `links.failover` and `links.return_after`; each transport's `redial`: `"off"` or `{ min_wait, max_attempts_h }`, `reality`'s default `{ "2m", 4 }`, `udp`'s `"off"` (it replaces `redial_on_loss`, `redial_min_wait` and `redial_max_per_hour`), and `skip_when_degraded`. All parsed and bounds-checked with their defaults, so the note's sample starts. What acts here: only `transports.reality.redial`, which sets today's node-wide loss rule (`path.LossRedial`: `Off`, `MinWait`, `MaxPerHour`) until link-health's H3b; `udp`'s `redial`, `links.*` and `skip_when_degraded` have no effect until the link-health ticket that uses each (docs/design/link-health.md#tickets).
3. Strict reading as `node.json` today: an unknown key, a duplicate, a null, a wrong type, an empty file, or a section of the other mode exits 78 naming the key.
4. The start refusals: no `transports` listed, a server with no role, `device.defaults.kill_switch: true` in `network` mode.
5. **Transport options.** `Configure(options json.RawMessage) error` is added to the transport interface (docs/design/link-health.md#the-plugin-interface). Core checks the file down to each `transports.<name>.options` object and passes it, unread, to its transport's `Configure`, which decodes and validates its own keys: `reality`'s `connect_timeout`, `unsent_limit_bytes`, `loss_threshold_percent` (was `redial_loss_threshold`; until link-health's H3b `reality` hands the parsed value back to the agent, an in-tree stopgap, which gives it to path's judge as `LossRedial.Threshold`), `udp`'s `max_send_mtu`. A refused option exits 78 naming `transports.<name>.options.<key>`. The flag is one per transport, `-transports.<name>.options`, a JSON object whose keys override the file's, key by key; option keys have no flags of their own.
6. Only the list flags grant: a sub-key flag of a transport or role that neither the file nor `-transports` / `-server.roles` lists exits 78.

## Out of scope
- Where the file lives and the `-config`/`-data`/`-cache` flags: TP-313.
- `config init`, `config check`, `-no-config` and exit 78 without a file: TP-311.
- Moving the lab and the tests off `THINKPOL_*`, the refusal of `THINKPOL_*` variables and dropping `THINKPOL_API_SOCKET`: TP-319. Until then the variables are read as today, so the lab stays green.
- Enforcing the transport and role allowlists against the map: TP-312.
- What `links.failover`, `links.return_after`, `skip_when_degraded` and `udp`'s `redial` do, and per-transport redial counters: link-health's H3a to H5. This ticket only parses and checks them.

## Acceptance
- [ ] every key in the note's table, `links.*`, `redial` and `skip_when_degraded` included, parses with its default, its bounds and its flag; a test walks the struct and fails if a key has no flag or a flag no key (an `options` object's keys are the transport's, not walked)
- [ ] the note's sample `config.json` starts a node; `links.*`, `skip_when_degraded` and `transports.udp.redial` set to non-defaults change nothing a test can see; tested
- [ ] `Configure` is on the transport interface; an `options` object reaches its transport's `Configure` unread; a bad option exits 78 naming `transports.<name>.options.<key>`; `-transports.reality.options` overrides the file key by key; tested
- [ ] `transports.reality.redial` `"off"` and its object form give today's loss-rule settings (`Off`, `MinWait`, `MaxPerHour`), `reality`'s `options.loss_threshold_percent` its `Threshold`; `transports.udp.redial: "off"` leaves `reality`'s redial on; tested
- [ ] an unknown key, a duplicate, a null, a wrong type, an empty file and a section of the other mode each exit 78 naming the key; table test
- [ ] no `transports`, a server with no role, and `kill_switch: true` in `network` mode each exit 78; tested
- [ ] a sub-key flag of an unlisted transport or role exits 78; the same flag with the entry listed is accepted; tested
- [ ] a `THINKPOL_*` setting variable still works as today (not refused); tested
- [ ] precedence flag > file > default holds for a scalar and a list key; tested
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac; `make test` passes on the remote Linux machine

## Notes
- 2026-12-11: no backwards compatibility: no aliases, no old names read (owner, Q2, Q5).
- 2026-12-11: `mode` is required in a file (Q3).
- 2026-12-11: only the list flags grant; a sub-key flag of an unlisted entry exits 78 (owner default).
- 2026-12-11: amended by link-health r4 and r5 (awaiting the owner's approval): `redial` per transport, plugin keys under `options`, validated by the transport's `Configure`; every link-health key parsed here with no effect until its ticket; only `reality`'s `redial` feeds the node-wide loss rule until H3b. Resized M → L: `Configure` and the link-health keys came on top of the revision's scope.
- One release (note, Tickets): C1 to C5 and C10 (TP-310, TP-311, TP-313, TP-314, TP-319) ship together; a binary with half of them reads a mix of the old and the new layout. How master stays green between their merges is the orchestrator's call.

## Log
- 2026-12-11 created in backlog (configuration revision r6, approved by the owner 2026-12-11)
- 2026-12-11 amended to link-health r4's configuration shape
- 2026-12-11 amended to link-health r5: all its keys parsed with no effect, `Configure` added, only `reality`'s `redial` acts until H3b; resized L
- 2026-12-12 the `THINKPOL_*` refusal moved to TP-319 (owner approved), so the lab stays green between the two
- 2026-12-13 backlog → in-progress — owner: tp-310-impl, branch: tp-310-config-json
