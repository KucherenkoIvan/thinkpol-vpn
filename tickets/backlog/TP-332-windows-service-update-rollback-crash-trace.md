---
id: TP-332
title: "Windows W7: service update and rollback, crash trace, offline diag"
milestone: M2w
area: agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-331]
refs: [docs/design/windows.md#crash-posture-boot-session-recovery, docs/design/windows.md#recovery]
needs_human: windows
owner: ""
branch: ""
---

## Goal
W7 of [TP-047](TP-047-windows-dataplane.md)'s split ([windows.md, Tickets](../../docs/design/windows.md#tickets)). `service update` and `-rollback` on NTFS with the displaced-image step; the crash trace; `rollback`; offline `diag` readers (TP-133).

## Acceptance
- [ ] unit: the update's crash matrix with the new rows on a temp root, on every OS
- [ ] session B3 continued (owner): update
- [ ] session B3 continued (owner): a forced bad update rolled back
- [ ] session B3 continued (owner): a panic's trace
- [ ] session B3 continued (owner): offline diag
- [ ] `go test ./...` passes on the Mac
- [ ] `make lint` passes (with the Windows build: `GOOS=windows` vet with `-tags windowsdevice` and `cmd/thinkpol` built for Windows)
- [ ] `GOOS=linux go vet ./...` and `GOOS=windows go vet ./...` pass
- [ ] `make test` passes on the remote Linux machine

## Notes
- 2026-12-12: windows.md r7 was approved by the owner. Sizes as estimated; plan for 1.5–2x.

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
