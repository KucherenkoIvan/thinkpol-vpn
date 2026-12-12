---
id: TP-327
title: "Windows W2: Wintun TUN, netcfg on winipcfg, interface binding"
milestone: M2w
area: dataplane/netcfg
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-326]
refs: [docs/design/windows.md#tun, docs/design/windows.md#addresses-mtu-and-routes]
needs_human: windows
owner: ""
branch: ""
---

## Goal
W2 of [TP-047](TP-047-windows-dataplane.md)'s split ([windows.md, Tickets](../../docs/design/windows.md#tickets)). Wintun `tun.Create` with the executable-directory check; netcfg on winipcfg (addresses, MTU and its changes, IPv6 MTU only from 1280, DAD and router discovery off, routes on the LUID, survey, watch, clear, inspect); `ifbind` and `blobs.bindTo` by `IP_UNICAST_IF`. Mechanism moves to `netcfg/doc.go`.

## Acceptance
- [ ] unit: netcfg's diff on a fake winipcfg, tested
- [ ] session A1 (owner): the LUID holds across runs
- [ ] session A1 (owner): an MTU change, and an IPv6 MTU below 1280 (refused or taken)
- [ ] session A1 (owner): equal-prefix route metrics; the lowest interface metric
- [ ] session A1 (owner): the adapter after `taskkill /F`; ours created beside the other Wintun client's
- [ ] `go test ./...` passes on the Mac
- [ ] `make lint` passes (with the Windows build: `GOOS=windows` vet with `-tags windowsdevice` and `cmd/thinkpol` built for Windows)
- [ ] `GOOS=linux go vet ./...` and `GOOS=windows go vet ./...` pass
- [ ] `make test` passes on the remote Linux machine

## Notes
- 2026-12-12: windows.md r7 was approved by the owner. Sizes as estimated; plan for 1.5–2x.

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
