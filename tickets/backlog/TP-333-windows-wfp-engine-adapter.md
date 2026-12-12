---
id: TP-333
title: "Windows W8: WFP engine adapter"
milestone: M2w
area: dataplane/firewall
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-326]
refs: [docs/design/windows.md#firewall-two-owners-two-sessions]
owner: ""
branch: ""
---

## Goal
W8 of [TP-047](TP-047-windows-dataplane.md)'s split ([windows.md, Tickets](../../docs/design/windows.md#tickets)). The WFP engine adapter: two sessions, the lock, engine errors and the forced re-apply, closing the dynamic session, the `Dnscache` process check; the library spike.

## Acceptance
- [ ] the library spike's checklist recorded in the Log, and the library chosen per decision 11
- [ ] unit: the fake engine, tested
- [ ] A0's WFP checks (W1) cover the device side
- [ ] `go test ./...` passes on the Mac
- [ ] `make lint` passes (with the Windows build: `GOOS=windows` vet with `-tags windowsdevice` and `cmd/thinkpol` built for Windows)
- [ ] `GOOS=linux go vet ./...` and `GOOS=windows go vet ./...` pass
- [ ] `make test` passes on the remote Linux machine
- [ ] files RR78 in RESIDUAL-RISKS.md

## Notes
- 2026-12-12: windows.md r7 was approved by the owner. Sizes as estimated; plan for 1.5–2x.
- 2026-12-12 (owner) decision (11) WFP library: `github.com/tailscale/wf` at a pinned commit if the spike passes its whole checklist, else wireguard-windows' syscall layer plus the calls it lacks.

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
