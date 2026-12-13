---
id: TP-076
title: "Kill switch (Windows)"
milestone: M2w
area: dataplane/firewall
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-334, TP-048]
refs: [D4, docs/design/windows.md#firewall-two-owners-two-sessions, docs/design/windows.md#crash-posture-boot-session-recovery]
needs_human: windows
owner: ""
branch: ""
---

## Goal
With the kill switch on, nothing leaves a Windows device when the tunnel is down, matching macOS and Linux behaviour from TP-048.

## Scope
W10 of [TP-047](TP-047-windows-dataplane.md)'s split ([windows.md, Tickets](../../docs/design/windows.md#tickets)): the kill switch on WFP: owners, change order, crash posture, allow-LAN, forwarding (F) layers, `linksMarked`, the stop note, its wiring. Mechanism moves to `firewall/doc.go`.

## Out of scope
- pf (macOS) and nftables (Linux) — TP-048.
- Wintun and the rest of the Windows data plane — TP-047.

## Acceptance
- [ ] killing the service with the kill switch on leaves no traffic flowing except to entries (and LAN with allow-LAN), on Windows
- [ ] after the agent crashes with the "everything" or "all but domestic" preset and the kill switch off, fail-closed behaviour matches TP-048 on Windows until the agent starts and connects again
- [ ] deliberate disconnect with the kill switch off removes the guard; with the switch on it stays
- [ ] unit: kill-switch goldens, tested
- [ ] unit: going down on the fake engine, tested
- [ ] session C2 (owner): the acceptance above on the device; the return-path filters repeated on the TUN
- [ ] `go test ./...` passes on the Mac
- [ ] `make lint` passes (with the Windows build)
- [ ] `GOOS=linux go vet ./...` and `GOOS=windows go vet ./...` pass
- [ ] `make test` passes on the remote Linux machine
- [ ] files RR77, RR79, RR80, RR81, RR84, RR87's kill-switch half and RR88 in RESIDUAL-RISKS.md
- [ ] files RR18, RR58, RR59 and RR62's Windows wording in RESIDUAL-RISKS.md

## Notes
- Split from TP-048 (independent review 2026-10-15): Windows half gated on TP-047 and a real Windows test host.
- It is W10 of TP-047's split ([windows.md](../../docs/design/windows.md#tickets)) and moved to M2w with the detour (owner, 2026-12-12). It depends on W9's ticket (TP-334), not on its epic.
- 2026-12-12: windows.md r7 was approved by the owner.
- 2026-12-12 (owner) decision (10) Boot window: static objects, gone at a full restart (RR77); persistent down-shape filters go with RR59 as one cross-OS ticket later.
- 2026-12-12 (owner) decision (17) The device doesn't forward: the forwarding checks stay unproven, and RR88 says so.
- 2026-12-12 (owner) decision (18) Forwarded clients get no LAN address but the entries (F uses `Direct` minus `lists.Local`), for now.

## Log
- 2026-10-15 created in backlog
- 2026-10-15 docs: board fix-ups (log order, refs, parked notes)
- 2026-12-12 docs: milestone M2w (owner, 2026-12-12); depends on W9 once filed, not on TP-047
- 2026-12-12 docs: depends_on TP-047 as the blocker until W9 is filed (TP-048 alone is done and read as startable)
- 2026-12-12 docs: updated to W10's row of windows.md r7 (approved); depends on TP-334 (W9)
