---
id: TP-330
title: "Windows W5: local API over a named pipe, the thinkpol group"
milestone: M2w
area: agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-328]
refs: [docs/design/windows.md#local-api-over-a-named-pipe]
needs_human: windows
owner: ""
branch: ""
---

## Goal
W5 of [TP-047](TP-047-windows-dataplane.md)'s split ([windows.md, Tickets](../../docs/design/windows.md#tickets)). The local API over the named pipe (`ServerHandshake`, the owner check); the `Principal` seam; the local group `thinkpol` made by install.

## Acceptance
- [ ] unit: `Policy` over principals and the DACL string, on every OS
- [ ] session B2 (owner): status, connect, disconnect, spaces, the settings commands and diag from an unelevated member's terminal
- [ ] session B2 (owner): `logs` from an elevated terminal only (admin-only, as on macOS and Linux)
- [ ] `go test ./...` passes on the Mac
- [ ] `make lint` passes (with the Windows build: `GOOS=windows` vet with `-tags windowsdevice` and `cmd/thinkpol` built for Windows)
- [ ] `GOOS=linux go vet ./...` and `GOOS=windows go vet ./...` pass
- [ ] `make test` passes on the remote Linux machine
- [ ] files RR43's Windows wording in RESIDUAL-RISKS.md

## Notes
- 2026-12-12: windows.md r7 was approved by the owner. Sizes as estimated; plan for 1.5–2x.
- 2026-12-12 (owner) decision (15) dropped: the tray is out of the detour (TP-049); the service keeps Windows' default DACL.

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
