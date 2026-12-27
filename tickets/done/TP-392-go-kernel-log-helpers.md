---
id: TP-392
title: "go-kernel's own helpers for gRPC's log and the log level"
milestone: M5
area: agent, localapi
stream: core
repo: thinkpol-vpn
size: S
depends_on: []
refs: [docs/design/control-plane.md#kernel-usage]
owner: agent-392-393
branch: tp-392-go-kernel-log-helpers
---

## Goal
go-kernel 0.24 has what this repo wrote for itself: gRPC's log goes through slog, and a level is read from a flag. thinkpol moves from 0.20 to it and drops its own two copies.

## Decisions
- The owner, 2026-12-27: yes, now, before the agent's bigger clean-up.
- A fatal gRPC error no longer goes to stderr as well: it is in the log, and gRPC itself ends the process, with status 1 and no trace.

## Won't handle
- The other helpers go-kernel got since (assets, rate limits, dead letters): nothing here needs them.

## Done when
`RouteGRPCLog`, its type and `agent.ParseLevel` are gone, `tpol logs` still shows gRPC's errors, and the log levels in `config.json` and `-log-level` work as before.

## Notes
- gRPC's lines in the log carry `library=grpc`, before `component=grpc`.
- On a device the reason of a fatal gRPC error is lost with the log in memory. grpc-go has one only for a service registered wrongly, which every start and every test of the local API would hit.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress — owner: agent-392-393, branch: tp-392-go-kernel-log-helpers
- 2026-12-27 in-progress → review — reviewed by go-paranoid and Grok, every finding answered
- 2026-12-27 merged; the two-device lab map names its network, the lab builds its maps with the new `tpol-admin`
