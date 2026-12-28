---
id: TP-413
title: "A member's Linux machine lets others in by a public port"
milestone: M5
area: agent, transports
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-063]
refs: [N8, C2, docs/design/nodes.md#processes]
owner: "agent-tp-413"
branch: "tp-413-member-gate"
---

## Goal
A Linux machine with a public address lets others in by `reality`, `udp` or a plugin while its member goes on using it. What strangers send is read by the gate (TP-063), and the process with rights gets only what passed.

## Decisions
- The owner, 2026-12-27, [step 3 of the design](../../docs/design/nodes.md#steps). The code is TP-063's: the one process takes the worker's side.
- The gate's packets go around the tunnel and the kill switch as TP-063's rule says and no further: answers to what came in, and TCP to the listeners' sites.
- The builder doesn't know a node's system. A Mac or a Windows PC whose map gives it a public listener leaves the listener out, says so, and runs everything else.
- A plugin's listener is allowed: its program is a process without rights already.

## Won't handle
- macOS and Windows: ingress is by `p2p` alone there.
- After a member's valid hello, REALITY's server reads the site's answer in the process with rights. Avoiding that means copying all of `reality`'s traffic through the gate. The site is the admin's own pick (RR37).
- A listener whose port can't be opened (taken, a strict `rp_filter`, no such address) isn't in the member's status, only in the log, which says why. It is tried again: a port or an address every 5 s, the setting at most 30 s apart.
- Mode LAN with two ways out (Wi-Fi and a cable): others come in by the default route's interface alone. The log names it.
- The machine's own firewall (ufw, firewalld) may close the port. Nobody opens it for the member.
- What a dead gate's connections still had to send, the kernel sends without a user: to strangers around the tunnel, as their connections have the listener's mark, and to sites not at all, as the kill switch drops it.
- The admin page still refuses LAN or tunnel beside a public port; a spec file takes it.

## Done when
In the lab, a device reaches the space through a member's Linux machine by `reality` and by `udp`, with the kill switch on there. Nothing else leaves that machine around the tunnel: a program that runs as the gate's user gets through the firewall only with answers to what came in and with TCP to the listeners' sites. Killed, frozen or fed garbage, the gate costs the member nothing but the others' links. A stranger gets the site's answer.

## Log
- 2026-12-28 created in backlog: the second half of TP-063
- 2026-12-28 "Done when": a test of the firewall's rule in place of one with the gate taken over (owner). To be built after TP-419, which changes the same code
- 2026-12-28 backlog → in-progress — owner: agent-tp-413, branch: tp-413-member-gate
- 2026-12-28 built: one process with a gate beside it, the gate's user held by a table of its own chain; `thinkpol-admin` takes the spec (its branch of the same name). Docs that said a public port needs a closed off node are corrected: nodes.md, config-revision.md, api-overview.md, the glossary, RR33, RR34, RR37
- 2026-12-28 two test races fixed on the way: nostr's websocket test, gRPC's logger in `cmd/thinkpol`'s tests
- 2026-12-28 reviewed by two models: no way around the tunnel found. Fixed: a taken port, or another address's, was shut to the member's own program by the tunnel; a gate that couldn't be joined with the links stayed. Found on the way: `nftables`' `Flush` says nothing when the kernel refuses rules for want of a module, so `PassUsers` reads its chain back; the kill switch, the IPv6 guard and the supervisor's tables don't yet
- 2026-12-28 master merged with TP-426: a switch, a leave and a start in no space end the gate and its rules, in the lab test too. Full lab: this ticket's tests pass
- 2026-12-28 found by the full lab and fixed here, a bug that came with TP-426: `thinkpol join` sometimes said that the service isn't running where it had stopped during the join
- 2026-12-28 in-progress → review
- 2026-12-28 review → done — merged; full lab green (RC 0, 5 min 32 s) on the join of master, this branch and TP-432. Not tried on a real member's machine with a firewall of its own (ufw, firewalld)
