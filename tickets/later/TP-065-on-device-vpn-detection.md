---
id: TP-065
title: "On-device VPN detection: what local apps can observe and mitigations"
milestone: later
area: research
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [docs/design/security.md#threat-model]
owner: ""
branch: ""
---

## Goal
Government-affiliated apps installed on members' devices can probe whether blocked services are reachable and look for VPN state (interfaces, routes, DNS, reachability). This ticket says exactly what a local app can observe on each OS the client targets, what thinkpol can and can't hide, and which mitigations are worth building (independent design review, 2026-10-13).

## Scope
- Per OS (macOS, Linux, Windows, Android): the observable signals: a TUN/utun interface and its name, routes and rules, DNS configuration, reachability and latency of blocked destinations, the platform's VPN APIs (Android's VpnService is detectable by design), process and network-extension lists.
- What each mitigation buys: "all but domestic" keeps domestic apps on the domestic path; per-app split tunnelling in userspace mode (R8) is the later mitigation; interface naming; anything else found.
- What can't be hidden, written down plainly for the threat model.

## Out of scope
- Implementing any mitigation: tickets from the findings.

## Acceptance
- [ ] a findings note in Notes: per OS, what is observable and what is mitigable
- [ ] docs/design/security.md's threat-model row on apps on a member's device and the PRD risk are updated to match

## Notes
- **The exit's address (2026-12-23).** Apps ask a "what is my address" service and report the answer. What it leads to, and where to put the servers, is in docs/design/security.md, "Where the servers stand".
- **Android, apps kept out of the VPN (2026-12-23, read, not tried).** `VpnService` can leave apps out, or let only chosen ones in. Such an app can still send through the tunnel: with Linux 5.7 or later any app may bind a socket to `tun0` (`SO_BINDTODEVICE`), and the exit's address is in the answer. So the client must also drop what these apps send: `ConnectivityManager.getConnectionOwnerUid` (Android 10) says who owns a flow, and "no owner found" has to mean refuse, as Android says the same of an app outside the VPN. A proxy on localhost without a password gives the exit away too; thinkpol opens none. That a VPN is on stays visible.

## Log
- 2026-10-13 created in backlog (TP-062)
