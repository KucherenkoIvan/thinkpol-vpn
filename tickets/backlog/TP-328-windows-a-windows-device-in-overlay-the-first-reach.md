---
id: TP-328
title: "Windows W3: a Windows device in 'overlay' — the first reach"
milestone: M2w
area: dataplane
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-327]
refs: [docs/design/windows.md#the-first-reach, docs/design/windows.md#dns, docs/design/windows.md#inbound-the-windows-firewall, docs/design/windows.md#coexistence]
needs_human: windows
owner: ""
branch: ""
---

## Goal
W3 of [TP-047](TP-047-windows-dataplane.md)'s split ([windows.md, Tickets](../../docs/design/windows.md#tickets)). The first reach: Windows → the owner's Mac over the tunnel. A Windows device: `supported` (device mode only, server refused as on macOS), state and runtime directories with their owners and DACLs, `openTrustedDir`, host lock, connect record; `routes` `"overlay"`'s layout with pinned metrics; `"all"` refused until W9; the zone's NRPT rule; `SystemUpstreams` and its change source; the TUN network set to Private. See [the first reach](../../docs/design/windows.md#the-first-reach) and [coexistence](../../docs/design/windows.md#coexistence).

## Acceptance
- [ ] unit: overlay layout goldens, including a same-prefix foreign route, on every OS
- [ ] unit: NRPT rendering, on every OS
- [ ] `up -routes all` exits 1 with `ErrUnsupported` naming `"overlay"`; tested
- [ ] session B1 step 0 (owner): the harness's `prepare` creates `%ProgramFiles%\thinkpol` and `%ProgramData%\thinkpol` owned by Administrators with the protected DACL and copies the binary, `wintun.dll`, node key, `space.pub` and map in
- [ ] session B1 step 1 (owner): `thinkpol dev keygen node` for the Windows node; its device section in the map spec with `reality` and `udp` links to a Linux server with ingress on that the Mac also links to; `thinkpol dev map build`
- [ ] session B1 step 2 (owner): the new map reaches the server, the Mac and the `prepare` folder; each running node takes it
- [ ] session B1 step 3 (owner): `thinkpol.exe up -routes overlay -connect` from the installed path
- [ ] session B1 step 4 (owner): ping and ssh the Mac by its overlay address over each transport, then again with the other Wintun client's TUN on
- [ ] session B1 (owner): the Wintun network's profile before and after the change to Private; Mac → Windows under Private as the owner allows; names resolving after the prompt's Cancel
- [ ] `go test ./...` passes on the Mac
- [ ] `make lint` passes (with the Windows build: `GOOS=windows` vet with `-tags windowsdevice` and `cmd/thinkpol` built for Windows)
- [ ] `GOOS=linux go vet ./...` and `GOOS=windows go vet ./...` pass
- [ ] `make test` passes on the remote Linux machine
- [ ] files RR83 (its `"overlay"` half) in RESIDUAL-RISKS.md
- [ ] files RR44 drops Windows; RR23 and RR69 gain their Windows lines; RR7 and RR51's Windows wording in RESIDUAL-RISKS.md

## Notes
- 2026-12-12: windows.md r7 was approved by the owner. Sizes as estimated; plan for 1.5–2x.
- 2026-12-12 (owner) decision (20) `"all"` refused on Windows until W9 (exit 1, `ErrUnsupported`, naming `"overlay"`); the ticket order stays.
- 2026-12-12 (owner) decision (21) The TUN network set to Private at each create.

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
