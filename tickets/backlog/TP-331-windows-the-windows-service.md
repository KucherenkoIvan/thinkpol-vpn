---
id: TP-331
title: "Windows W6: the Windows service"
milestone: M2w
area: agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-330]
refs: [docs/design/windows.md#service, docs/design/windows.md#recovery]
needs_human: windows
owner: ""
branch: ""
---

## Goal
W6 of [TP-047](TP-047-windows-dataplane.md)'s split ([windows.md, Tickets](../../docs/design/windows.md#tickets)). The service: `sc.exe` as LocalSystem, `Render`, install, uninstall, restart on failure, the intended-stop marker, connect-on-boot. From here the owner can use Windows daily in `"overlay"`.

## Acceptance
- [ ] unit: `Render` goldens, tested
- [ ] unit: install and uninstall on a fake `Runner`, tested
- [ ] session B3 (owner): install
- [ ] session B3 (owner): reboot, and connect-on-boot connects
- [ ] session B3 (owner): `taskkill /F` and the restart
- [ ] session B3 (owner): uninstall
- [ ] `go test ./...` passes on the Mac
- [ ] `make lint` passes (with the Windows build: `GOOS=windows` vet with `-tags windowsdevice` and `cmd/thinkpol` built for Windows)
- [ ] `GOOS=linux go vet ./...` and `GOOS=windows go vet ./...` pass
- [ ] `make test` passes on the remote Linux machine
- [ ] files RR87 (its restart-loop half) in RESIDUAL-RISKS.md

## Notes
- 2026-12-12: windows.md r7 was approved by the owner. Sizes as estimated; plan for 1.5–2x.
- 2026-12-12 (owner) decision (19) No Start-menu shortcut and no new rollback options: recovery disables the service first.

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
