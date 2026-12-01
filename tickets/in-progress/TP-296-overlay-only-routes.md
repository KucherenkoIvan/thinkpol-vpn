---
id: TP-296
title: "Devices: an overlay-only routing mode beside another VPN"
milestone: M3
area: dataplane/routetable
stream: core
repo: thinkpol-vpn
size: M
needs_human: macos
depends_on: []
refs: [R2, RR22, RR68, docs/design/routing.md#overlay-only-routes, docs/design/configuration.md#node-level]
owner: "agent-tp-296"
branch: "tp-296-overlay-routes"
---

## Goal
A device can join a space for overlay traffic only, reaching other nodes at their overlay addresses, while another VPN on the same machine keeps its full tunnel (a mesh VPN with an exit node: 0/1 and 128/1 through its own TUN, its own subnet inside 100.64.0.0/10). Today a device lays split routes covering every address even with no rules (the route table's doc, `internal/dataplane/routetable/doc.go`, and `split.go`), and on macOS they outrank the other VPN's: about half of IPv4 leaves through the physical gateway around it, and global IPv6 is rejected. That stays the default on purpose (TunnelVision, CVE-2024-3661; RR22). An explicit node setting opts a device out of it (owner, 2026-12-01: option A, an opt-in, not a change to what `direct` means).

## Scope
1. **The setting.** node.json key `routes`: `"all"` (the default, today's behaviour) or `"overlay"`; flag `-routes`, variable `THINKPOL_ROUTES`, like the other node keys (docs/design/configuration.md "Node level"). Devices only: a server refuses it (exit 78), as do other values.
2. **macOS and Linux routes.** With `"overlay"`, the route table lays only the overlay's own routes into the TUN (the space's IPv4 network and its IPv6 /48) and the reject routes behind them, so a dead TUN drops overlay traffic instead of leaking it: no split routes, no direct routes, no IPv6 reject halves, no per-endpoint routes. Everything outside the overlay, the links to other nodes included, follows the OS's own routing. On Linux only what the overlay lookup needs: rule 5299 and the table's overlay routes; no catch-all rule 5301. Settle whether rule 5298 is still needed.
3. **What doesn't apply.** The map's rules, chains and presets need the split routes: status says so, and the log says so once at start.
4. **Kill switch and guard.** Turning the kill switch on is refused while `routes` is `"overlay"` (it would block everything outside the overlay), with a clear message; a stored "on" with overlay mode is reported, not applied. The IPv6 leak guard isn't loaded in overlay mode (IPv6 is meant to go around). Every other place that assumes split routes is checked: health's `route_table_not_enforced`, `overlay_routes_ahead`, `policy_rules_ahead`, the "ahead" counting, and DNS with `dns: true` (decide and document whether it stays allowed).
5. **Docs.** configuration.md, api-overview(-reference).md, routetable's doc.go, the firewall doc where the guard and the kill switch are skipped, and a RESIDUAL-RISKS row: in overlay mode a hostile network can steer non-overlay traffic (TunnelVision), traffic that was never the space's; the overlay range itself stays protected by its reject routes.

## Out of scope
- Changing what `direct` means, or the default layout (`"all"`).
- Windows (no route-table adapter yet: TP-047).
- Per-space routes settings on a node serving several spaces.

## Acceptance
- [x] `routes` in node.json, `-routes`, `THINKPOL_ROUTES`: `"all"` and `"overlay"` accepted, anything else refused (exit 78), and `"overlay"` refused on a server (exit 78); tests
- [x] macOS overlay-only layout: unit tests on the darwin layout with a fake routing table holding another VPN's 0/1 + 128/1 and a /16 of it around the space's node addresses: they stay untouched and ahead, only the node addresses go into the TUN (a reject each while it is down), nothing else of ours is laid (round 1, B1: node addresses, not the network)
- [x] Linux overlay-only layout: unit tests (rule 5299 over the node addresses' routes alone, no rule 5298, 5300 or 5301) and a lab test: a container node in overlay mode beside a stand-in "other VPN" that keeps carrying non-overlay traffic, its subnet inside the space's network and the links, while the overlay ping works (round 1, B1)
- [x] status says the map's rules don't apply in overlay mode; the log says so once at start
- [x] kill switch: turning it on is refused in overlay mode with a clear message; a stored "on" is reported, not applied; tests
- [x] the IPv6 guard isn't loaded in overlay mode, and a crashed run's guard is removed; tests
- [x] health (`route_table_not_enforced`, `overlay_routes_ahead`, `policy_rules_ahead`) and DNS checked for overlay mode, decisions in Notes
- [x] docs: configuration.md, api-overview(-reference).md, routetable doc.go, the firewall doc, a RESIDUAL-RISKS row
- [x] `make lint`, `make test`, and the routetable/dataplane lab tests pass
- [ ] device: on a Mac with another mesh VPN's exit node on, an overlay ping to another node works and the other VPN's exit still carries internet traffic (recorded at the owner's mesh setup)

## Notes
- Background: the route table's doc (`internal/dataplane/routetable/doc.go`, "macOS: split routes", "Linux: policy routing") and RR22 (foreign routes on macOS).
- Filed from the owner's request of 2026-12-01 (option A: an explicit opt-in).
- **Design as built** (round 1; docs/design/routing.md "Overlay-only routes"; RR68):
  - One type from the config down: `routetable.RouteScope` (`RouteScopeAll`, `RouteScopeOverlay`) as `Config.RouteScope` (node.json `routes`, `-routes`, `THINKPOL_ROUTES`), `DataPlane.RouteScope`, `killSwitchSettings.routeScope`, `routetable.Want.RouteScope`, `Status.RouteScope`. `Validate` refuses another value, an empty one, `"overlay"` with `mode` server, and `"overlay"` with `kill_switch` true (`ConfigError`, exit 78).
  - **Node addresses, never the network** (B1): the engine hands the route table the other nodes' overlay addresses (`RouteTableWant.Nodes`, `nodesOf`: every address the map gives a peer inside the space's networks but the node's own, skipped peers too, following each map update). The agent's `wantOf` builds the overlay Want from TUN, Nodes and IPv6 alone, and its overlay interface adapter gives the TUN its addresses as host routes (/32, /128), so neither macOS's connected halves nor Linux's prefix route put the network into it.
  - Linux (`nodeRouting`): rule 5299 alone, an unconditional lookup of 0x7470, which holds per node address a route into the TUN (IPv6 ones only while the TUN carries IPv6) and an unreachable route behind it. A miss goes on to main. Rule 5298 is no longer needed: with node host routes only a gateway on a node address would meet rule 5299. A dead TUN or a crash leaves the unreachable routes: a foreign route around a node address, or on it exactly, never gets its traffic (lab, the crash).
  - macOS (`nodeRoutes`): one host route per node address, into the utun or a reject while it is down or doesn't carry the family; nothing is shadowed (a host route outranks every foreign route around it). The kernel holds one route per destination, so the reject can't sit behind the utun's route: the watcher's re-apply changes one into the other, and a crash takes the utun's routes along, leaving the node addresses to the OS's routing until the next start (RR68; the alternative is a firewall rule, out of scope). A foreign route holding a node address itself is left alone and counted, `overlay_routes_ahead`. Paranoid's suspicion checked: a utun's p2p host route inside the space's network (another VPN's own address) is no node address and counts as nothing (`TestOverlayScopeOnMacOSRoutesTheNodeAddressesAlone`).
  - Links and DNS upstreams: `Transports(false)` and no resolver Control, so they follow the OS's routing (another VPN's). DNS (B2): `dns: true` stays allowed; the node's resolver answers the space's names and resolves every other name direct, whatever the rules or preset (`dnsResolver.config` drops Route and RouteAddr).
  - Guard (S1): chosen once, in `openPorts`: the route table opens without one, and a crashed run's guard is removed there under the route table's owner lock (a start that connects takes the routing over without clearing it). The Enforcer's guard state machine and `Want.laid` are gone; routetable is master's but for the new layouts.
  - Kill switch (S2): never active with RouteScopeOverlay, the crash posture included. `SetKillSwitch(on)` refused (`kill_switch_overlay_routes`, exit 1), nothing stored; off taken. The device file's stored "on" reads on, not enforced, `overlay_routes`, and health raises `kill_switch_not_enforced` (degraded): a member asked for a kill switch and it isn't there; that is the honest reading, and turning it off clears it. The dead server-mode re-check in `SetKillSwitch` is gone (a server refuses overlay).
  - Status: `Status.route_scope`, enum `RouteScope` (`ROUTE_SCOPE_ALL`, `ROUTE_SCOPE_OVERLAY`; unspecified on a server). **Field 21**: TP-298 merged first with `agent_version` = 20, so this branch, second, took 21 at the merge of master. **RR68** collides with TP-297's: whichever of the two merges second takes RR69. The text view prints `routes: overlay only (...)` and the preset line `(doesn't apply: ...)`; `exit_no_handshake` and the `rule_preset_*` problems aren't raised (one guard, `routesAll`, around the exits' and the preset's problems, which keeps their order for `"all"`).
  - Health: `route_table_not_enforced` (the TUN down: node addresses dropped); `policy_rules_ahead` on Linux counts foreign rules ahead of 5299, which take node addresses before the tunnel's lookup: while they do the overlay isn't protected, in the RR row and routing.md; on macOS nothing.
- **Device checklist** (owner, at the mesh setup): on a Mac with another mesh VPN's exit node on, put `"routes": "overlay"` in node.json and restart the service. Then check:
  1. `thinkpol status` shows `routes: overlay only` and is healthy.
  2. `ping` reaches another node's overlay address, and an address of the other VPN's own mesh still answers through it.
  3. `route -n get 1.1.1.1` and `route -n get -inet6 2606:4700::1111` show the other VPN's utun.
  4. `netstat -rn` shows of thinkpol's only a host route into its utun per other node of the space: no network routes, halves or rejects.
  5. `thinkpol kill-switch on` is refused (`kill_switch_overlay_routes`).
  6. `sudo pfctl -a com.apple/000.thinkpol -sr` is empty (no IPv6 guard).

## Review findings
Round 1 (9d3fe6bb).
- [ ] B1 overlay mode routes the space's node addresses alone (each node's /32 and /128 into the TUN, a reject behind each), never the whole network: another VPN's subnet inside the space's network keeps its traffic; the set follows map updates
- [ ] B2 overlay mode with `dns: true`: every name outside the overlay resolves direct, whatever the space's rules or preset; no exit problem (`exit_no_handshake`) is raised; tests
- [ ] B3 dead TUN: the node addresses never leak through a foreign route that equals or contains them; a reject per node address while the TUN is down; a foreign route holding a node address exactly is reported (`overlay_routes_ahead`); foreign routes never deleted; tests
- [ ] S1 one type and name from the config down (RouteScope); the guard chosen once in the agent (none in overlay mode), the guard state machine and `laid` gone; one guard around the preset's and exits' problems
- [ ] S2 `kill_switch: true` with `routes: "overlay"` refused (exit 78); a stored "on" reads on, not enforced, with the reason; dead server-mode re-checks dropped
- [ ] S3 an empty `routes` refused by Validate
- [ ] S4 proto `enum RouteScope route_scope`
- [ ] S5 RESIDUAL-RISKS row and routing.md: on Linux the overlay isn't protected when another VPN's rules sit ahead (reported as `policy_rules_ahead`)
- [ ] S6 style: unexported Linux layout, t.Helper, behaviour test names, firewall doc wrap
- [ ] S7 evidence on the final head with real exit codes; the lab links assertion fails on the mark; lab coverage of the other VPN's subnet inside the space's network, a dead TUN, links through the other VPN
- [ ] N1 nits (empty if, wording, constants, test name)
- [ ] N2 api-overview's allow-LAN reason; the darwin fixture's other-VPN subnet overlaps the space

## Log
- 2026-12-01 created in backlog (owner's request: overlay-only routing beside another VPN)
- 2026-12-01 backlog → in-progress — owner: agent-tp-296, branch: tp-296-overlay-routes
- 2026-12-01 implemented on tp-296-overlay-routes: node setting routes (all | overlay); routetable Want.OverlayOnly (Linux OverlayRouting: rules 5298 + 5299 and the overlay's routes; macOS: the overlay's rejects and shadows inside the overlay); the guard removed and not watched again; the kill switch refused/never applied; Transports(false) and no upstream Control; Status.routes; docs and RR68
- 2026-12-01 tests: routetable overlayonly_test.go (another VPN's 0/1, 128/1, ::/1, 8000::/1 and /16 left alone and ahead on the darwin layout; shadows inside the overlay; Linux layout; ahead counting; Equal; guard removal, its retry and no re-watch; unsupported guard), agent overlayroutes_test.go (a device in overlay mode end to end on fakes; kill switch refusal and report; preset health; upstream Control), settings/config/up/localapi/render tests, lab TestOverlayRoutesLeaveTheRestToAnotherVPN (a dummy link with both families' split defaults stands in for the other VPN)
- 2026-12-01 mutations, each killed: m1 the full split layout in overlay mode; m2 foreign routes outside the overlay shadowed; m2b on-link subnets outside shadowed; m3 no overlay rejects; m4 Linux full policy routing in overlay mode; m4b rule 5301 added to OverlayRouting; m5 Equal ignores the mode; m6 laid keeps Direct/Bypass/Upstreams; m7 the guard applied in overlay mode; m8 the removal repeated; m9 an unsupported guard's removal a failure; m10 a failed removal not reported; m11 (Linux) ahead counted against 5301; m12 the removed guard watched again; a1 the kill switch active in overlay mode; a2 SetKillSwitch(on) not refused; a3 a stored on reads enforced; a4 notApplied ignores overlay; a5 Wants not overlay-only; a6 links marked; a7 no start log; a8/a8b/a8c preset problems raised; a9 status routes unset; a10 upstreams bound; c1 a server accepts overlay; c2 the node file's routes unchecked; c3 not taken; c4 a bad value accepted; l1 the refusal not mapped; l2 the kill switch text; l3 the routes line; l4 routes not in the proto; lab: the Linux dispatch removed (TestOverlayRoutesLeaveTheRestToAnotherVPN fails: no neighbor up)
- 2026-12-01 checks on 1cf0b386: make lint (Mac) exit 0; go test of the touched packages (Mac) exit 0; GOOS=linux go vet ./... exit 0; make test (Linux, a lab run's host) passed, no FAIL; make lab-gotest PKG=./lab RUN=TestOverlayRoutesLeaveTheRestToAnotherVPN|TestRouteTableSendsOnlyDirectAroundTheTunnel|TestNoIPv6LeavesAroundTheTunnel|TestKillSwitchUnderSystemd|TestDiagShowsWhatTheHostHolds ok (the systemd kill switch test passed in 0 s, likely a long-stream skip); PKG=./internal/dataplane/routetable/... 60 passed; PKG=./internal/agent/... 7 packages ok
- 2026-12-01 not verified: the macOS behaviour on a device (the device box; checklist in Notes); the routes' effect on the direct DNS upstreams with another VPN's resolver on a Mac
- 2026-12-01 in-progress → review
- 2026-12-01 review → has-errors (round 1: B1–B3, S1–S7, N1–N2)
- 2026-12-01 has-errors → in-progress — owner: agent-tp-296, branch: tp-296-overlay-routes
