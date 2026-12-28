---
id: TP-386
title: "The agent's ports speak its own words, and lint holds the direction"
milestone: M5
area: agent, cmd
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-404]
refs: [docs/design/control-plane.md#kernel-usage]
owner: agent-tp-386
branch: tp-386-agent-ports
---

## Goal
The agent's logic imports none of the packages that touch the host. Its ports use its own types, one place binds them, and the check refuses the import from then on, as it does for the data plane since October.

## Decisions
- The owner, 2026-12-27: the agent gets go-kernel's layout, in steps that merge one by one, each after a full lab run of its own. go-kernel's checker is the bar: no finding in the packages this step makes. An exception says its reason in the code; code isn't bent to please the tool.
- What members see doesn't change, and the kill switch never opens, not for a moment.
- `agent.go` is the only file that knows ports and adapters. `internal/agent` is a feature of its own, outside `internal/features/`, as go-kernel's docs allow a program with only one.
- `adapters/host` binds routes, firewall, interfaces and DNS (`routetable`, `firewall`, `netcfg`, `dns`); `adapters/engine` binds the data plane; `adapters/servers` binds the supervisor and its workers.
- `RouteEnforcer` and `KillSwitch` take the agent's types: marks and pf or nftables rules are the adapter's. So do `spaceServer` and `workerReporter`.
- `runtime.GOOS` in a policy becomes a capability that `cmd/thinkpol/platform.go` fills in. The transports are made there too.
- The route table's status exists twice, not four times. `path.RedactError` moves out of `path`.
- The supervisor, the worker, their messages and the service install stay as they are: infrastructure that starts processes. DESIGN.md says so, and that `netmap`, `lists` and `internal/dataplane/rules` are domain that thinkpol-admin imports too.

## Won't handle
- `diag` shows the host as each adapter sees it: its reports stay the adapters' types, an exception with that reason.
- The engine's use of wireguard-go's `tun.Device`.

## Done when
The agent's `logic-imports-adapter`, `port-bound-outside-root` and `logic-reaches-host` exceptions are gone but for `diag`'s. The full lab passes.

## Notes
- The supervisor's types reach further than the two ports: `config.go`, `configinit.go`, `configresolve.go`, `node.go`, `p2p.go`, `platform.go`, `resolver.go` and `status.go` name them.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 plugins, the crash trace and the two ports with the supervisor's types added, the owner's yes
- 2026-12-27 rewritten to the plan the owner approved (go-kernel's layout for the agent, step by step)
- 2026-12-28 backlog → in-progress — owner: agent-tp-386, branch: tp-386-agent-ports
