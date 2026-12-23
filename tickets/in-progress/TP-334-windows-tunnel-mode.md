---
id: TP-334
title: "Windows: all traffic through the tunnel, without leaks"
milestone: M2w
area: dataplane/firewall
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-331]
refs: [D4, R4, docs/design/windows.md#addresses-mtu-and-routes, docs/design/windows.md#dns, docs/design/windows.md#firewall-two-owners-two-sessions]
needs_human: windows
owner: agent-tp-334
branch: tp-334-windows-tunnel
---

## Goal
Mode `tunnel` works on Windows as on macOS and Linux: the rules decide what goes direct, everything else and every DNS query goes through the tunnel, and IPv6 doesn't leak.

## Decisions
- The guard is built on the Windows Filtering Platform, on what TP-326's probe showed and nothing else. Library: `tailscale/wf` at a pinned commit if it can do what we need, else wireguard-windows' own calls (decision 11).
- While connected, DNS goes only through the tunnel: a resolver on the LAN is refused (decision 16, RR85).
- Many direct routes may install slowly; until they're in, that traffic goes through the tunnel (decision 14, RR82).

## Won't handle
- Another program's firewall rules that let its traffic pass before ours (RR78); `diag` lists them.
- Two full-tunnel VPNs at once: thinkpol says which adapter is in the way, and doesn't fight it.

## Done when
On the owner's machine: a page shows the exit's address, DNS and IPv6 leak checks are clean, `domestic-direct` sends domestic addresses direct, and unplugging Wi-Fi for a cable keeps it working.

## Notes
- Read the probe's report first; plan B for each "no" is in `git show 76976bfb:tickets/backlog/TP-047-windows-dataplane.md`.
- The older texts: `git show 76976bfb:tickets/backlog/TP-333-windows-wfp-engine-adapter.md`, `git show 76976bfb:tickets/backlog/TP-334-windows-routes-all-the-wfp-guard-dns-on-the-tun.md`. Where they differ, this ticket wins.

## Log
- 2026-12-12 created in backlog (windows.md r7, approved by the owner 2026-12-12)
- 2026-12-23 rewritten as one feature; absorbs TP-333
- 2026-12-23 backlog → in-progress — owner: agent-tp-334, branch: tp-334-windows-tunnel
