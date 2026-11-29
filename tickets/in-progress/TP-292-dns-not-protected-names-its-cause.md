---
id: TP-292
title: "dns_not_protected names its cause"
milestone: M2
area: agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [RR2, R4, docs/design/api-overview-reference.md#status]
owner: agent-tp-292
branch: tp-292-dns-cause
---

## Goal
When DNS isn't protected, thinkpol says why, not only `dns_not_protected` ("the system may resolve names outside the tunnel"): `status`, `connect` and `diag` name the cause, e.g. a network service with DNS set by hand, which the design keeps as a fallback. Today the macOS and Linux adapters know the cause but lose it (the macOS one counts services and domains without naming them), and the agent reduces it to a bool.

## Scope
- `internal/dataplane/dns`: a Problem carries short causes for people beside its detail; `Causes(problem)` reads them; an unprotected problem that names none gets one fallback cause.
- macOS (`system_darwin.go`): a service with DNS set by hand (named by its service name), other resolvers by source (`/etc/resolver`, another service's supplemental domains), an override that doesn't hold or fails (named by service), and every applying cause at once, not only the first.
- Linux: systemd-resolved domains on another link (named by link) or global; resolv.conf rewrite failing or another program's file.
- Any OS: pointing the OS at the node failing (the agent's own wrap).
- Agent: `Status.DNSCauses`; local API: `Health.dns_causes` (additive, proto field); text status prints them beside `dns_not_protected`; `Connect`'s `dns_not_protected` refusal carries them as its detail and the client prints them after the existing text, keeping the code and exit 1; `diag` carries them through its status.
- Design: api-overview.md, api-overview-reference.md, the dns package doc.

## Out of scope
- Windows: no system DNS adapter there yet.
- New per-platform detection beyond what the adapters already find.
- Changing the health code or what counts as unprotected.

## Acceptance
- [ ] (a) `thinkpol status` (text and JSON) shows, beside `dns_not_protected`, a short cause per cause found, e.g. `DNS set by hand on "Wi-Fi"`, `another resolver takes names under example.net (/etc/resolver)`, `the DNS override on "Wi-Fi" didn't hold`, `systemd-resolved link eth1 has domain ~example.net`. The health code stays `dns_not_protected` (no API break; additive field only).
- [ ] (b) `thinkpol connect`'s error names the cause(s) after the existing text, keeping the `[dns_not_protected]` code and exit code 1.
- [ ] (c) `thinkpol diag` carries the same cause(s).
- [ ] (d) A cause never includes a DNS server's address or anything private beyond the service or link name and the match domain; documented in the design.
- [ ] (e) docs/design/api-overview.md and api-overview-reference.md describe the new field and text (additive, marked "(owner, 2026-11-29)"); the dns package doc matches.
- [ ] (f) Tests at each layer over fakes (injected store and resolved readers): the macOS DNS-set-by-hand case from a recorded-style listing (sanitized, documentation addresses), a supplemental-resolver case, and a Linux systemd-resolved case; each mutation-checked.
- [ ] (g) `make lint`, `make test` green; the DNS-related lab tests the change touches pass in the lab (named in the Log).

## Notes
- Owner, 2026-11-29: the warning should name its cause (a Mac's Wi-Fi with DNS servers set by hand showed only `dns_not_protected`; finding why took an analysis). Do it before the next device sitting.
- Where the cause is lost today: `dynamicStore.Problem` (macOS) counts services and domains; `resolved.check` (Linux) names links by index; the agent keeps `dns.Unprotected(problem)` only; the local API's `dns_not_protected` refusal has no detail.

## Log
- 2026-11-29 created in backlog (owner asked for it)
- 2026-11-29 backlog → in-progress — owner: agent-tp-292, branch: tp-292-dns-cause
