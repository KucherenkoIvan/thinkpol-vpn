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
- [x] macOS overlay-only layout: unit tests on the darwin layout with a fake routing table holding another VPN's 0/1 + 128/1 and its /16: they stay untouched and ahead, the overlay network goes into the TUN with its reject route behind, nothing else of ours is laid
- [x] Linux overlay-only layout: unit tests (rule 5299 and the overlay routes only, no rule 5301) and a lab test: a container node in overlay mode with a stand-in "other VPN" route that keeps carrying non-overlay traffic while the overlay ping works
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
- **Design as built** (docs/design/routing.md "Overlay-only routes"; RR68):
  - `routes` is `Config.Routes` (`agent.RoutesAll`, `agent.RoutesOverlay`); the node file's key is checked strictly; `Validate` refuses another value and `"overlay"` with `mode` server (`ConfigError`, exit 78). An empty value (a Config built in Go, not loaded) reads as `"all"`.
  - The route table gets `routetable.Want.OverlayOnly`, from the agent's adapter (`routeTable.overlayOnly`); the engine doesn't know. `Want.laid` drops Direct, Bypass and Upstreams, so they lay nothing out and `Want.Equal` ignores them (no re-apply when the rules change).
  - Linux (`OverlayRouting`): rule 5298, rule 5299 and the table's overlay routes with their unreachable routes. **Rule 5298 stays**: without it a route given with its device whose gateway lies inside the overlay's range would meet rule 5299 and the TUN. No rule 5300 (nothing to come before) and no 5301.
  - macOS (`splitRoutes`): only the overlay's reject routes, plus the shadows of foreign routes and untrusted on-link subnets lying inside the overlay; nothing outside the overlay is shadowed.
  - Links and DNS upstreams: `Transports(false)` and no resolver Control in overlay mode, so they follow the OS's routing (another VPN's). On macOS a bound socket would reach nothing the other VPN's routes cover.
  - IPv6 guard: the Enforcer removes it (`Guard.Close`, a crashed run's included) once the routes in place are overlay-only, and applies none. It removes it once, retries a failure every RetryAfter (`guard_failed` meanwhile), and takes `ErrGuardUnsupported` as nothing to remove.
  - Kill switch: never active in overlay mode, the crash posture included, so a crashed run's kill switch is removed at the start. `SetKillSwitch(on)` is refused with `agent.ErrKillSwitchOverlayRoutes` and stores nothing (local API `kill_switch_overlay_routes`, FailedPrecondition, exit 1); off is taken. A stored "on" (the device file's or the node's `kill_switch`) reads `enforced` false, `error` `overlay_routes`, health `kill_switch_not_enforced` (degraded).
  - Status vocabulary: a field rather than a health problem, since the mode is a choice and not a fault: `Status.Routes` (proto `routes = 20`, empty on a server; an added field, so the schema version stays). The text view prints `routes: overlay only (...)`, and the preset line says `(doesn't apply: ...)`. The preset's own problems (`rule_preset_unavailable`, `_not_enforced`, `_incomplete`) aren't raised in overlay mode. The start logs one info line saying what doesn't apply.
  - Health: `route_table_not_enforced` keeps its meaning (the overlay's routes; TUN down). `overlay_routes_ahead` is unchanged (foreign host routes inside the overlay, macOS). `policy_rules_ahead` counts on Linux the foreign rules ahead of 5299 instead of 5301 (another VPN's rules usually count: the TUN's own subnet route in main still serves the overlay where they look main up), and on macOS nothing.
  - DNS: `dns: true` stays allowed and the default: the node's resolver answers the overlay's names. If another VPN wins the OS's resolver, `dns_not_protected` says so. `dns: false` leaves DNS to the other VPN.
  - The diag's `routes` (host part, the routing table) and the status's `routes` (the setting) are different objects' fields.
- **Device checklist** (owner, at the mesh setup): on a Mac with another mesh VPN's exit node on, put `"routes": "overlay"` in node.json and restart the service. Then check:
  1. `thinkpol status` shows `routes: overlay only` and is healthy.
  2. `ping` reaches another node's overlay address.
  3. `route -n get 1.1.1.1` and `route -n get -inet6 2606:4700::1111` show the other VPN's utun.
  4. `netstat -rn` shows no thinkpol routes but the overlay's `reject` route(s) and its two halves.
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
