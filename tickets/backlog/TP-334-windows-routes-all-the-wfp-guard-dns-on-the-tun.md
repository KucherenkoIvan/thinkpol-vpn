---
id: TP-334
title: "Windows W9: routes 'all', the WFP guard, DNS on the TUN"
milestone: M2w
area: dataplane
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-332, TP-333]
refs: [docs/design/windows.md#addresses-mtu-and-routes, docs/design/windows.md#dns, docs/design/windows.md#firewall-two-owners-two-sessions]
needs_human: windows
owner: ""
branch: ""
---

## Goal
W9 of [TP-047](TP-047-windows-dataplane.md)'s split ([windows.md, Tickets](../../docs/design/windows.md#tickets)). `routes` `"all"`: split routes without rejects or upstream routes, diffs, the route record, the links' and upstreams' binding and re-bind; the guard on WFP with the DNS and `Dnscache` blocks, its wiring split from the kill switch's; DNS on the TUN; `"all"` allowed, with the other-full-tunnel log line. Mechanism moves to `firewall/doc.go` and `dns/doc.go`.

## Acceptance
- [ ] unit: layout and guard goldens, tested
- [ ] unit: the change order on the fake engine, tested
- [ ] session C1 (owner): leak checks
- [ ] session C1 (owner): direct-route timings (decision 14)
- [ ] session C1 (owner): an `IP_UNICAST_IF` socket reaching an address no route on its interface names; Defender's inbound block against a soft WFP permit
- [ ] `go test ./...` passes on the Mac
- [ ] `make lint` passes (with the Windows build: `GOOS=windows` vet with `-tags windowsdevice` and `cmd/thinkpol` built for Windows)
- [ ] `GOOS=linux go vet ./...` and `GOOS=windows go vet ./...` pass
- [ ] `make test` passes on the remote Linux machine
- [ ] files RR82, RR85, RR86, RR83's `"all"` half; RR17's Windows half closed in RESIDUAL-RISKS.md
- [ ] files RR3, RR15, RR21 and RR22's Windows wording in RESIDUAL-RISKS.md

## Notes
- 2026-12-12: windows.md r7 was approved by the owner. Sizes as estimated; plan for 1.5–2x.
- 2026-12-12 (owner) decision (14) Slow direct routes: decided after C1; meanwhile accepted, tunnelled while they install.
- 2026-12-12 (owner) decision (16) Under `"all"`, DNS only through the tunnel: no LAN or direct-set resolver while connected (RR85), stated in security.md.

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
