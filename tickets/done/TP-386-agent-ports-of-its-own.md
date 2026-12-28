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

- A data plane made without a connection or a membership: the code that makes one always gives both, and the check for it is gone with its test.

## Done when
The agent's `logic-imports-adapter`, `port-bound-outside-root` and `logic-reaches-host` exceptions are gone but for `diag`'s. The full lab passes.

## Notes
- The supervisor's types reach further than the two ports: `config.go`, `configinit.go`, `configresolve.go`, `node.go`, `p2p.go`, `platform.go`, `resolver.go` and `status.go` name them.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 plugins, the crash trace and the two ports with the supervisor's types added, the owner's yes
- 2026-12-27 rewritten to the plan the owner approved (go-kernel's layout for the agent, step by step)
- 2026-12-28 backlog → in-progress — owner: agent-tp-386, branch: tp-386-agent-ports
- 2026-12-28 built. What the ticket left open:
  - `agent.go` binds a node's ports, and `servespace.go` those of a server's worker, which is a process of its own. Their neighbors still name an adapter's type where they hold one (`Platform`, the listeners, the status) or an OS function (`transports.go`), which the check allows a composition root. `diag` needs no exception for the same reason.
  - What differed by `runtime.GOOS` are two capabilities of the platform: whether the kill switch and the routes know a link's socket by its mark, and whether a p2p link's address needs a route of its own first.
  - The rules for p2p links and for what counts as the local network are `domain`'s now. `archcheck` already refuses a host package in `domain` and `application`, so lint got no new rule.
  - `internal/dataplane/rules` is named in DESIGN.md as domain, but thinkpol-admin can't import it: it is internal. It imports `netmap` and `lists`.
  - Status and diagnose stay beside the local API until TP-405: as a query they would be longer, since the status holds the engine's own.
  - On the way a change of mode opened the kill switch for a moment, with the old engine still set: `TestAConnectedDeviceChangesItsMode` found it before any merge. The local network is laid out again only while the connection runs, as before.
  - The code isn't shorter: three packages say in their own types what one file passed along.
- 2026-12-28 review by Grok and go-paranoid: no order of events opens the kill switch or changes a route. Fixed: a server's worker let go of expired links every 30 s, not 10 s; `agent.go` binds the machine for a server too; DESIGN.md said more than lint holds.
- 2026-12-28 found on the way, in `master` too: closing the resolver with a query under way never ended, so a disconnect at that moment hung the node. Answering a query no longer takes the lock that closing holds (`internal/dataplane/dns`).
- 2026-12-28 in-progress → review — `make lint`, `make test`, `-race` on the agent's packages and the resolver's, and the full lab (one run, all of it passed) on 320984c8. Before that `TestNodesMeetWithoutTheirServers` failed once beside six other lab tests: it needs 22–23 s of its 30 s on `master` as here, 4 runs of 4 on each.
- 2026-12-28 review → done: merged. In the merge check a test came back that had gone with its file: a worker's resolver gets the upstreams of a later config. Lint and the moved packages' tests pass on it; the lab run on 320984c8 stands, nothing but that test and the ticket came after.
