---
id: TP-318
title: "Docs for the configuration revision"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: S
depends_on: [TP-310, TP-311, TP-312, TP-313, TP-314, TP-315, TP-316, TP-317]
refs: [docs/design/config-revision.md#tickets]
owner: ""
branch: ""
---

## Goal
The docs describe the built revision: docs/design/configuration.md is rewritten for r6, and the CLI reference covers the new commands and flags.

## Scope
1. docs/design/configuration.md rewritten for r6; config-revision.md marked built, or folded in.
2. The CLI reference: `config init`, `config check`, `-no-config`, `split-tunnel`, the location flags, the per-key flags.
3. Any doc, runbook or package doc that names an old key, file, variable or command (grep for them).

## Out of scope
- Behaviour changes: the other tickets of the revision.

## Acceptance
- [ ] a grep for `node.json`, `device.json`, `THINKPOL_MODE` and the other old names finds none outside history, tickets and config-revision.md
- [ ] configuration.md matches the code's keys, defaults and bounds
- [ ] `make lint` passes

## Notes
- 2026-12-11: the docs ticket comes last (owner default).

## Log
- 2026-12-11 created in backlog (configuration revision r6, approved by the owner 2026-12-11)
- 2026-12-17 depends_on: TP-319 dropped, TP-310 (already listed) did its work
