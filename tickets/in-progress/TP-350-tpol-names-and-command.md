---
id: TP-350
title: "`tpol`: names that say thinkpol, and a short command"
milestone: M3
area: dataplane/dns
stream: core
repo: thinkpol-vpn
size: S
depends_on: []
refs: [N3, docs/design/routing.md#dns]
owner: agent-tp-350
branch: tp-350-tpol
---

## Goal
A machine's name says which program it belongs to: `mac.home.tpol.internal` instead of `mac.home.internal`. And `tpol status` works wherever `thinkpol status` does.

## Decisions
- The zone is `<space>.tpol.internal` on every OS (owner, 2026-12-23: the old names could be any program's). It stays under `.internal`, which is reserved for private use, so it can never hide a real domain. The word is in one place in the code.
- `thinkpol service install` puts `tpol` beside the binary and `service uninstall` takes it away: a link to `thinkpol` on macOS and Linux, a `tpol.cmd` on Windows. A `tpol` that isn't ours is left alone, and install says so.
- On Windows neither name can be typed from an ordinary folder today, so install also adds thinkpol's folder to the machine's `PATH`, and uninstall takes it out. The value keeps its registry type, and the rest of it is never rewritten.
- Messages and docs go on saying `thinkpol`.

## Won't handle
- The old names: they stop resolving (no backward compatibility).
- `service update` from a version before this doesn't make `tpol`; `service install` does.

## Done when
In the lab a device resolves its peers under the new zone in both modes and nothing under the old one, and `tpol status` works after `service install` and is gone after `service uninstall`.

## Notes
- PRD N3 names the zone: change it there, marked (owner, 2026-12-23).

## Log
- 2026-12-23 filed and started: owner's request
