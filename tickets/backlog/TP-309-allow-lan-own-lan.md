---
id: TP-309
title: "Allow-LAN reaches the device's own LAN, with the kill switch on or off"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-314]
refs: []
owner: ""
branch: ""
---

## Goal
With allow-LAN on, a member reaches hosts on the LAN the device is on (a printer, a NAS) directly, whether or not the kill switch is on. Only the device's own private subnets go direct; everything else follows the rules as today.

## Context
- Allow-LAN only adds the private LAN ranges to the kill switch's allow list (internal/agent/killswitch.go, `rules`, the `allowLAN` branch). Routing never reads it.
- So with the kill switch off, LAN traffic goes wherever the rules send it. Under the "everything" preset that is the tunnel: the member can't reach a printer or a NAS although allow-LAN is on.
- A member expects allow-LAN to work whether or not the kill switch is on. The owner decided on 2026-12-06 that it should.

## Scope
The owner's direction; the implementer designs the details and writes them in docs/design/routing.md.
1. Allow-LAN on sends the device's **own** LAN direct: only the private subnets the device is actually on (its interfaces' on-link prefixes that fall inside the local ranges, `firewall.LAN`), not every private range. A public on-link subnet still goes through the tunnel, as docs/design/routing.md requires today (LocalNet, TunnelVision).
2. It follows the device as it roams: the direct routes change with the interfaces' prefixes, through the route machinery that already re-applies on network changes.
3. The kill switch's allow list narrows to the same subnets, so the two agree.
4. Allow-LAN off: the LAN goes where the rules send it, unchanged.
5. DNS to the LAN while down stays refused even with allow-LAN (owner, 2026-11-12).
6. It fits the rule that only the rules decide what bypasses the tunnel: describe allow-LAN as a rule the device adds, and say where it sits among the rules.
7. Overlay-only route scope (`routes: overlay`): say what allow-LAN means there, or that it doesn't apply.

## Out of scope
- Changing where `allow_lan` is configured; the configuration revision owns that (see Notes).
- DNS to the LAN while down (stays refused).

## Acceptance
- [ ] with the kill switch off, allow-LAN on, preset "everything": a host on the device's LAN is reachable directly; a host on another private range is not (it goes through the tunnel); in the lab, in a network namespace, never on a developer's host
- [ ] the same with the kill switch on
- [ ] roaming to another LAN moves the direct routes and the kill switch's allow list; tested
- [ ] a public on-link subnet is not sent direct; tested
- [ ] Linux and macOS both covered (macOS by unit tests of the route and pf rules if no lab)
- [ ] docs/design/routing.md and the kill switch section of the PRD or design docs updated; status shows which subnets allow-LAN sends direct
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac; `make test` and the routing lab pass on the remote Linux machine

## Notes
- The configuration revision (docs/design/config-revision.md, approved by the owner 2026-12-11) keeps `allow_lan` as a device default in `config.json` (`device.defaults.allow_lan`) and as a member's preference in `preferences.pb`.
- Depends on TP-314: a member's `allow_lan` choice is stored in `preferences.pb`, falling back to `device.defaults.allow_lan`, so the routing change reads its setting from the file TP-314 builds.

## Log
- 2026-12-06 created in backlog (owner decision: allow-LAN works with the kill switch off)
