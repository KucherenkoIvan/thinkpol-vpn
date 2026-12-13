---
id: TP-047
title: "Windows data plane"
milestone: M2w
area: dataplane
stream: core
repo: thinkpol-vpn
size: epic
depends_on: [TP-019, TP-021, TP-046, TP-075, TP-102]
refs: [D1]
needs_human: windows
owner: ""
branch: ""
---

## Goal
A Windows device does what a macOS or Linux device does on master, from the CLI: the detour, after coalescing and the configuration revision (owner, 2026-12-13: coalescing is the priority; Windows is then built on the new configuration layout once; it was before both, owner, 2026-12-12). The first goal is reaching the owner's Mac from Windows over the tunnel.

## Scope (split)
The design is [docs/design/windows.md](../../docs/design/windows.md) (r7, approved by the owner 2026-12-12). Its tickets W1–W11 ([Tickets](../../docs/design/windows.md#tickets)) are filed: W1 TP-326, W2 TP-327, W3 TP-328 (the first reach), W4 TP-329, W5 TP-330, W6 TP-331, W7 TP-332, W8 TP-333, W9 TP-334, W10 TP-076, W11 TP-335. This epic stays open until they are done.

## Out of scope
- The tray, invite links and the space switcher: M5 (TP-049, TP-051).
- A Windows server; Windows 10; Windows on ARM.

## Acceptance

## Notes

Earlier rounds: r1–r4 of the note were reviewed in five rounds (2026-11-15 and 2026-11-16, go-paranoid, Fable, pocket-torvalds, Grok); their findings are folded into the note, and the round tables are in this file's git history before r5. In r5 the owner questions and the split moved to the note.

Decision numbers below are the note's ("Decided"). A0 runs at the end of W1, before any golden filter is written, as a SYSTEM scheduled task; the harness takes the app ID and SID to permit as parameters, so the probe can permit itself. A0 has no TUN: "connected" there is a TCP flow passing under a dynamic permit for its destination on the uplink, with a static block-all beneath.

### A0 checklist

The device (a stripped Windows 11 build):
- the edition and Smart App Control's state, recorded;
- present and working: BFE and WFP, Defender Firewall, the network-list service (a network's category can be read and set), the service control manager, the NRPT (a local rule is honoured by `Resolve-DnsName`).

Other VPN clients (the note's "Coexistence"):
- the network adapters, their pools and GUIDs, and their routes;
- the WFP providers and sublayers present, with their weights, and any hard permits at our layers.

WFP:
- an unsigned elevated binary runs at all (Smart App Control, if on, has no "Run anyway": [source 39](../../docs/design/windows.md#appendix-sources));
- static objects survive `taskkill /F` and dynamic ones don't;
- closing a dynamic session deletes its objects at once;
- a dynamic filter works inside a static sublayer;
- a key re-added in the transaction that deleted it;
- two transactions on one session (`FWP_E_TXN_IN_PROGRESS`, or joined);
- a static replace by key during a "connected" flow drops nothing (and whether flows are re-authorised);
- **live flows after their permit goes**: open a direct TCP flow, a UDP/53 flow and (DoH set on the uplink) `Dnscache`'s DoH connection first, then delete or close their permit, and separately add a block over them; record whether packets still pass;
- **same-key OR**: one filter with two consecutive remote-address conditions; a packet to each address passes (and a third address doesn't);
- the kill switch's Close leaves the guard whole;
- 1k and 10k-condition filters and the chunked fallback;
- **forwarding** (not on this device, which doesn't forward: these stay unproven, RR88; kept for a device that does); kill switch in place, allow-LAN on, block-all beneath, down and "connected":
  - **return path**: the egress and arrival filters, keyed on the uplink as the TUN stands in (C2 repeats it on the TUN), pass a routed client's flow and its reply; each alone passes only its half, so neither is ANDed away;
  - a flow to an entry and to a direct destination, and their replies, pass; down, UDP/53 to an entry on the LAN passes (RR88);
  - **no other LAN address**, the stand-in filters removed: the router (UDP/53, its web page), another LAN host and a client-side address are dropped; so is a client's packet to a non-direct internet address;
  - **NAT**: a temporary F block on the client's address, then on the uplink's, shows which one a reply carries at F (ICS, hotspot, WinNAT);
  - without NAT (17c): an unsolicited packet from a direct address to a routed client passes (RR88);
  - the guard alone: forwarded IPv4 passes.

BFE and SCM:
- `net stop bfe` with a throwaway `sc.exe` service depending on BFE: BFE's state when the dependent gets its stop (expected RUNNING), what's removed, whether recovery restarts the dependent and starts BFE, how long BFE's RPC lags its RUNNING;
- the throwaway service, with `actions= restart/5000`, dies four times: whether a fifth start happens (the last action repeats);
- Fast Startup: which of the service, the static objects, the volatile key, the adapter and the routes survive "Shut down".

Pipe: a member's `CreateNamedPipe` on the name fails, a non-admin can't create under the prefix; the client connects **twice** and the second connection's handle shows the DACL and the owner (SYSTEM as a SYSTEM task, Administrators from an elevated terminal); impersonation at Identification reads the caller, and an anonymous dial is no one.

DNS:
- the DNS block under `pktmon`; the `Dnscache` block with DoH set on the uplink, on 443 and on 5355 to a unicast address (both refused), with mDNS to 224.0.0.251 passing;
- `tasklist /svc /fi "services eq dnscache"`: `Dnscache` alone in its process; the process token holds `NT SERVICE\Dnscache` (and which other service SIDs).

Files and the firewall:
- **the running image**: with a copy of the probe running from a test directory, renaming a file over it fails and renaming it aside succeeds, the process running on; `CreateHardLink` to it works;
- the owner an elevated `mkdir` under `%ProgramData%` gets (the user or Administrators), and that the probe can set Administrators as owner;
- whether a SYSTEM scheduled task listening on a non-loopback address raises Defender's prompt.

Later sessions, as they need a TUN: A1, an IPv6 MTU below 1280 (refused or taken) and the lowest interface metric, which of two equal-prefix routes wins, and our adapter created beside the other Wintun client's; B1, the Wintun network's profile before and after W3's change to Private, Mac → Windows under Private (with the echo rule and sshd as the owner allows), names resolving after the prompt's Cancel, and the first reach again with the other client's TUN on; C1, an `IP_UNICAST_IF` socket reaching an address no route on its interface names, and Defender's inbound block beating a soft WFP permit.

May stay unproven on this device, and their rows say so:
- ND at ALE (needs native IPv6; RR81);
- WSL2 (NAT and mirrored), Docker and Hyper-V, if not installed (RR79): `curl -4`, `curl -6`, `dig` at the uplink's resolver, with the down shape and with the guard.

Nothing to probe: the preshutdown timeout (`sc.exe` sets it; nothing depends on its value).

### Plan B: if A0 says no

| Check | If no |
|---|---|
| static survives `taskkill /F`, dynamic doesn't | the crash posture can't rest on sessions: stop and redesign with persistent filters (decision 10) |
| dynamic filter in a static sublayer | everything static, narrowed by the start-time cleanup as on macOS (direct stays until the restart, RR18); going down deletes by key and exits non-zero on a failure |
| closing a dynamic session deletes its objects | going down deletes by key; a failure exits non-zero (BFE ends a dead process's session) |
| re-adding a key in the deleting transaction | static filters alternate slots too |
| a static replace keeps a flow we meant to keep | static filters alternate slots, so a flow is never unmatched |
| a live flow stops when its permit goes or a block arrives | the blocks move to a per-packet layer (`OUTBOUND_TRANSPORT`, `INBOUND_TRANSPORT`) or the agent aborts the flows; the crash-posture sentence and RR18's Windows wording wait on it |
| consecutive same-key conditions OR | one address range per filter, same weight and action; F's "from the set to the LAN ranges" becomes a filter per pair; A1 times them (decision 14) |
| SCM repeats the last failure action | the action list grows, and RR87 says restarts stop after it: `sc.exe start thinkpol` by hand |
| every pipe instance carries the DACL | our own listener passes the descriptor to every instance |
| forwarding meets F as designed | RR88 and RR79 say "leaks" for forwarded clients; a follow-up for the F layers |
| `SOURCE_INTERFACE_INDEX` matches traffic arriving from the TUN | `IP_LOCAL_INTERFACE`, then `IP_PHYSICAL_ARRIVAL_INTERFACE`; if none, routed clients can't use the tunnel and RR88 says so |
| F sees the client's address on a reply | the reply filters name the address A0 saw (the uplinks', re-applied when they change) |
| BFE RUNNING when a dependent gets its stop | nothing: every non-intended stop exits non-zero anyway |
| SCM restarts the dependent after `net stop bfe` | `sc.exe start thinkpol` by hand or a reboot (RR78) |
| Fast Startup keeps the static objects | yes: "Shut down" is no way out (runbook); no: it is, and the wording says so |
| the protected prefix refuses non-admins | the non-fatal Listen and the owner-SID check carry it; a squatting row comes back |
| the service SID matches `Dnscache` alone | no `Dnscache` block anywhere; `Problem` reports it (RR86) |
| 10k conditions in one filter | chunked filters (only if the OR row holds) |
| an unsigned binary runs | a certificate (OV or SignPath) before anything else; decision 13 reopens |
| a running image renames aside | update and uninstall stop the service with the marker first, and refuse to run from the installed path |
| kernel ND meets ALE | the ND permit (weight 7) is harmless; RR81 narrows |
| WSL2 or Docker leaks | RR79 says "leaks" instead of "unproven"; a follow-up for the F layers |

## Log
- 2026-10-10 created in backlog
- 2026-10-15 docs (backlog grooming): depends on TP-075; Windows service scope from TP-046
- 2026-10-15 docs (backlog grooming, review fixes): depends_on TP-046; removed redundant split note
- 2026-12-12 docs: windows.md r5 refreshed to master for the Windows CLI detour (owner, 2026-12-12); split, sessions and questions moved to the note; milestone M2w proposed for the detour
- 2026-12-12 docs: windows.md r6, two reviews applied (update's displaced-image step, upstream routes, the first reach, inbound firewall, ticket-owned residual rows); A0 checklist and plan B extended
- 2026-12-12 docs: windows.md r7: the delta check's seven findings and the owner's answers applied (Decided list, the owner's machine, coexistence with other VPN clients); A0 gains the stripped-build and coexistence checks
- 2026-12-12 docs: windows.md r7 approved by the owner; split filed as TP-326 to TP-335 and TP-076 (W10)
- 2026-12-13 docs: the detour moves after coalescing and the configuration revision (owner, 2026-12-13); TP-326 depends on TP-318
