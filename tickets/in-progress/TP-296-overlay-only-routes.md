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
refs: [R2, RR22, docs/design/routing.md#route-table, docs/design/configuration.md#node-level]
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
- [ ] `routes` in node.json, `-routes`, `THINKPOL_ROUTES`: `"all"` and `"overlay"` accepted, anything else refused (exit 78), and `"overlay"` refused on a server (exit 78); tests
- [ ] macOS overlay-only layout: unit tests on the darwin layout with a fake routing table holding another VPN's 0/1 + 128/1 and its /16: they stay untouched and ahead, the overlay network goes into the TUN with its reject route behind, nothing else of ours is laid
- [ ] Linux overlay-only layout: unit tests (rule 5299 and the overlay routes only, no rule 5301) and a lab test: a container node in overlay mode with a stand-in "other VPN" route that keeps carrying non-overlay traffic while the overlay ping works
- [ ] status says the map's rules don't apply in overlay mode; the log says so once at start
- [ ] kill switch: turning it on is refused in overlay mode with a clear message; a stored "on" is reported, not applied; tests
- [ ] the IPv6 guard isn't loaded in overlay mode, and a crashed run's guard is removed; tests
- [ ] health (`route_table_not_enforced`, `overlay_routes_ahead`, `policy_rules_ahead`) and DNS checked for overlay mode, decisions in Notes
- [ ] docs: configuration.md, api-overview(-reference).md, routetable doc.go, the firewall doc, a RESIDUAL-RISKS row
- [ ] `make lint`, `make test`, and the routetable/dataplane lab tests pass
- [ ] device: on a Mac with another mesh VPN's exit node on, an overlay ping to another node works and the other VPN's exit still carries internet traffic (recorded at the owner's mesh setup)

## Notes
- Background: the route table's doc (`internal/dataplane/routetable/doc.go`, "macOS: split routes", "Linux: policy routing") and RR22 (foreign routes on macOS).
- Filed from the owner's request of 2026-12-01 (option A: an explicit opt-in).

## Log
- 2026-12-01 created in backlog (owner's request: overlay-only routing beside another VPN)
- 2026-12-01 backlog → in-progress — owner: agent-tp-296, branch: tp-296-overlay-routes
