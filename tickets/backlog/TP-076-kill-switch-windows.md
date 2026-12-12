---
id: TP-076
title: "Kill switch (Windows)"
milestone: M2w
area: dataplane/firewall
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-047, TP-048]
refs: [D4]
needs_human: windows
owner: ""
branch: ""
---

## Goal
With the kill switch on, nothing leaves a Windows device when the tunnel is down, matching macOS and Linux behaviour from TP-048.

## Scope
- Windows Filtering Platform (WFP) kill-switch rules: only entry endpoints allowed, plus LAN with allow-LAN.
- Rules stay in place if the service crashes, until the service restores them (same acceptance themes as TP-048, on Windows).

## Out of scope
- pf (macOS) and nftables (Linux) — TP-048.
- Wintun and the rest of the Windows data plane — TP-047.

## Acceptance
- [ ] killing the service with the kill switch on leaves no traffic flowing except to entries (and LAN with allow-LAN), on Windows
- [ ] after the agent crashes with the "everything" or "all but domestic" preset and the kill switch off, fail-closed behaviour matches TP-048 on Windows until the agent starts and connects again
- [ ] deliberate disconnect with the kill switch off removes the guard; with the switch on it stays

## Notes
- Split from TP-048 (independent review 2026-10-15): Windows half gated on TP-047 and a real Windows test host.
- It is W10 of TP-047's split ([windows.md](../../docs/design/windows.md#tickets)) and moved to M2w with the detour (owner, 2026-12-12). It depends on W9's ticket, not on its epic: until the split is filed, `depends_on` holds TP-047 (open) as the blocker; filing replaces it with W9's id.

## Log
- 2026-10-15 created in backlog
- 2026-10-15 docs: board fix-ups (log order, refs, parked notes)
- 2026-12-12 docs: milestone M2w (owner, 2026-12-12); depends on W9 once filed, not on TP-047
- 2026-12-12 docs: depends_on TP-047 as the blocker until W9 is filed (TP-048 alone is done and read as startable)
