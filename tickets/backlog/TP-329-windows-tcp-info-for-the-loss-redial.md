---
id: TP-329
title: "Windows W4: TCP info for the loss redial"
milestone: M2w
area: dataplane/transport
stream: core
repo: thinkpol-vpn
size: S
depends_on: [TP-328]
refs: [docs/design/windows.md#transports]
needs_human: windows
owner: ""
branch: ""
---

## Goal
W4 of [TP-047](TP-047-windows-dataplane.md)'s split ([windows.md, Tickets](../../docs/design/windows.md#tickets)). `SIO_TCP_INFO` for TP-303's loss redial on Windows.

## Acceptance
- [ ] unit: counter parsing, tested
- [ ] session B1 repeat (owner): `redial_on_loss` shown in status
- [ ] `go test ./...` passes on the Mac
- [ ] `make lint` passes (with the Windows build: `GOOS=windows` vet with `-tags windowsdevice` and `cmd/thinkpol` built for Windows)
- [ ] `GOOS=linux go vet ./...` and `GOOS=windows go vet ./...` pass
- [ ] `make test` passes on the remote Linux machine

## Notes
- 2026-12-12: windows.md r7 was approved by the owner. Sizes as estimated; plan for 1.5–2x.

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
