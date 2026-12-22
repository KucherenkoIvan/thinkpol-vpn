---
id: TP-326
title: "Windows W1: Windows build, device harness, A0 probe, trusted directories"
milestone: M2w
area: build
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-313]
refs: [docs/design/windows.md#tickets, docs/design/windows.md#the-first-reach, docs/design/windows.md#files-and-paths, docs/design/windows.md#crash-posture-boot-session-recovery]
needs_human: windows
owner: ""
branch: ""
---

## Goal
W1 of [TP-047](TP-047-windows-dataplane.md)'s split ([windows.md, Tickets](../../docs/design/windows.md#tickets)). The Windows build in `make lint` and `make build-windows` (pinned Wintun, decision 12); the device harness with its `prepare` step ([the first reach](../../docs/design/windows.md#the-first-reach)) and the A0 probe (`internal/windowsdevice`); `trusteddir` on Windows (trusted owners, DACL, junctions); `BootSession`. A0's checklist is in [TP-047's Notes](TP-047-windows-dataplane.md#a0-checklist).

## Acceptance
- [ ] unit: DACL rules on parsed descriptors, tested
- [ ] unit: boot-key states on a fake registry, tested
- [ ] session A0 (owner): the stripped build's edition, Smart App Control and services recorded
- [ ] session A0 (owner): the WFP, BFE and SCM, pipe, DNS and files checks of TP-047's A0 checklist run, results recorded
- [ ] session A0 (owner): other VPN clients' adapters, routes, WFP providers and sublayers listed
- [ ] `go test ./...` passes on the Mac
- [ ] `make lint` passes, now with the Windows build this ticket adds
- [ ] `GOOS=linux go vet ./...` and `GOOS=windows go vet ./...` pass
- [ ] `make test` passes on the remote Linux machine

## Notes
- 2026-12-12: windows.md r7 was approved by the owner. Sizes as estimated; plan for 1.5–2x.
- 2026-12-12 (owner) decision (8) Windows 11 only.
- 2026-12-12 (owner) decision (9) The device sessions A0, A1, B1–B3, C1–C3.
- 2026-12-12 (owner) decision (12) `wintun.dll` fetched by pinned hash, embedded behind the build tag, verified and rewritten at start.
- 2026-12-12 (owner) decision (13) Unsigned for the owner-only CLI.
- 2026-12-13 (owner): depends on TP-318, the configuration revision's last ticket, so the board enforces the new order: coalescing, then the configuration revision, then Windows. Coalescing is the priority; Windows is then built on the new configuration layout once.

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
- 2026-12-13 docs: depends on TP-318 (owner, 2026-12-13: Windows after the configuration revision)
