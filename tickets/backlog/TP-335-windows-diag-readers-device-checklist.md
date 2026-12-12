---
id: TP-335
title: "Windows W11: diag readers for WFP and the service, device checklist"
milestone: M2w
area: agent
stream: core
repo: thinkpol-vpn
size: S
depends_on: [TP-076]
refs: [docs/design/windows.md#mechanism-moves-to-package-docs-at-their-tickets]
needs_human: windows
owner: ""
branch: ""
---

## Goal
W11 of [TP-047](TP-047-windows-dataplane.md)'s split ([windows.md, Tickets](../../docs/design/windows.md#tickets)). Windows diag readers for WFP and the service; the note's mechanism moved into package docs; the device checklist.

## Acceptance
- [ ] session C3 (owner): `diag` online
- [ ] session C3 (owner): `diag` offline after a crash
- [ ] session C3 (owner): `net stop bfe`
- [ ] session C3 (owner): Fast Startup
- [ ] `go test ./...` passes on the Mac
- [ ] `make lint` passes (with the Windows build: `GOOS=windows` vet with `-tags windowsdevice` and `cmd/thinkpol` built for Windows)
- [ ] `GOOS=linux go vet ./...` and `GOOS=windows go vet ./...` pass
- [ ] `make test` passes on the remote Linux machine

## Notes
- 2026-12-12: windows.md r7 was approved by the owner. Sizes as estimated; plan for 1.5–2x.

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
