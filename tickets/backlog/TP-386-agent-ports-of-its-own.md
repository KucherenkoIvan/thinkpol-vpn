---
id: TP-386
title: "The agent's ports speak its own words, and lint holds the direction"
milestone: M5
area: agent, localapi, cmd
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-385]
refs: [docs/design/control-plane.md#kernel-usage]
owner: ""
branch: ""
---

## Goal
The agent imports none of the packages that touch the host. Its ports use its own types, one place in `cmd/thinkpol` binds them, and lint refuses the import from then on, as it does for the data plane since October.

## Decisions
- The owner, 2026-12-27: ports and adapters as go-kernel's docs describe them, and all of the agent's clean-up.
- `RouteEnforcer` and `KillSwitch` take the agent's types: what may leave is a rule of the domain, marks and pf or nftables rules are the adapter's. `internal/agent/host` adapts `routetable`, `firewall`, `netcfg` and `dns`.
- `runtime.GOOS` in a policy becomes a capability `cmd/thinkpol/platform.go` fills in. The transports are made there too.
- `localapi.Node` is split by who calls: controls, joining, maps, diagnostics. A joining machine has no `Node` that never runs.
- The agent's errors carry their code (go-kernel's `ddd.DomainError` with details, from its current version), and the two tables in `localapi` go.
- The route table's status exists twice, not four times. `path.RedactError` moves out of `path`.

## Won't handle
- `diag` shows the host as each adapter sees it: its reports stay the adapters' types, the one exception in the lint rule.
- The engine's use of wireguard-go's `tun.Device`.

## Done when
A depguard rule for `internal/agent` stands with that one exception, and `make lint` passes. What members see hasn't changed. The full lab passes.

## Log
- 2026-12-27 created in backlog
