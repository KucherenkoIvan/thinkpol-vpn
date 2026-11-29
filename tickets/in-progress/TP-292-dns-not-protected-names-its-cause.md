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
- [x] (a) `thinkpol status` (text and JSON) shows, beside `dns_not_protected`, a short cause per cause found, e.g. `DNS set by hand on "Wi-Fi"`, `another resolver takes names under example.net (/etc/resolver)`, `the DNS override on "Wi-Fi" didn't hold`, `systemd-resolved link eth1 has domain ~example.net`. The health code stays `dns_not_protected` (no API break; additive field only). `Status.DNSCauses` (dns.Causes of the same Problem as DNSUnprotected), proto `Health.dns_causes = 3` (additive); text `degraded: dns_not_protected (cause; cause)`, JSON `health.dns_causes`. TestDNSCausesReachStatusDiagAndCLI (sanitized, empty while protected), TestUnprotectedDNSIsReportedAndRetried, TestAnUntaggedProblemIsUnprotected.
- [x] (b) `thinkpol connect`'s error names the cause(s) after the existing text, keeping the `[dns_not_protected]` code and exit code 1. The refusal rides as `dns_not_protected:<causes>` (like `start_failed:<step>`); the client prints `… the tunnel stays up (<causes>) [dns_not_protected]`, exit 1; an older server's bare code reads as before. TestConnectNamesWhyDNSIsNotProtected (stderr, exit 1, status with the causes, the log-only detail absent), TestTheCLIControlsTheNode.
- [x] (c) `thinkpol diag` carries the same cause(s). Through its `status` (statusProto): TestDNSCausesReachStatusDiagAndCLI writes the diag JSON and finds them.
- [x] (d) A cause never includes a DNS server's address or anything private beyond the service or link name and the match domain; documented in the design. Causes are fixed templates over a service's UserDefinedName, an interface name, match domains (first three, then a count) and the fixed paths /etc/resolver, /etc/resolv.conf; details for the log stay out (dns.unprotectedError keeps them apart). TestDNSSetByHandNamesTheService checks the hand-set servers appear in no cause; documented in api-overview-reference.md (health vocabulary) and the dns package doc.
- [x] (e) docs/design/api-overview.md and api-overview-reference.md describe the new field and text (additive, marked "(owner, 2026-11-29)"); the dns package doc matches. api-overview.md stderr row; reference: health vocabulary, `Status` fields, `diag`, the refusal table; dns doc.go "Protection is checked, never assumed"; RESIDUAL-RISKS.md RR2's Mitigation names the causes.
- [ ] (f) (Mac parts done, Linux test not yet run: see Log) Tests at each layer over fakes (injected store and resolved readers): the macOS DNS-set-by-hand case from a recorded-style listing (sanitized, documentation addresses), a supplemental-resolver case, and a Linux systemd-resolved case; each mutation-checked.
- [ ] (g) `make lint`, `make test` green; the DNS-related lab tests the change touches pass in the lab (named in the Log).

## Notes
- Owner, 2026-11-29: the warning should name its cause (a Mac's Wi-Fi with DNS servers set by hand showed only `dns_not_protected`; finding why took an analysis). Do it before the next device sitting.
- Where the cause is lost today: `dynamicStore.Problem` (macOS) counts services and domains; `resolved.check` (Linux) names links by index; the agent keeps `dns.Unprotected(problem)` only; the local API's `dns_not_protected` refusal has no detail.

## Log
- 2026-11-29 created in backlog (owner asked for it)
- 2026-11-29 backlog → in-progress — owner: agent-tp-292, branch: tp-292-dns-cause
- 2026-11-29 scope: shared plumbing plus the causes the macOS and Linux adapters already find; no new detection; Windows has no system DNS adapter (out of scope). dns: unprotectedError (cause for a person, detail for the log), Causes, PointingFailed, CauseUnnamed; macOS names services (Setup:/Network/Service/<id> UserDefinedName), other resolvers per source, overrides that fail or don't hold, and reports every cause, not only the first; Linux names resolved's links (otherLinkDomains, link names injected) and resolv.conf's causes; agent Status.DNSCauses, Connect keeps the problem's tree; localapi Health.dns_causes, text beside the problem, the refusal's detail
- 2026-11-29 tests: TestCausesReadsEveryNamedCause, TestPointingFailedKeepsTheCausesItWraps, TestDomainListCutsALongList; darwin TestDNSSetByHandNamesTheService (testdata/scutil/show-dns-set-by-hand.txt, scutil show answers built in its shape, documentation addresses), TestOtherResolversAreNamedBySource, TestAnOverrideThatDoesNotHoldNamesTheService; resolv.conf causes in TestResolvConfProblemReportsAWriteThatDoesNotSettle and TestResolvConfADeferredUpdateThatFailsShowsInProblem; Linux TestResolvedOtherLinksAreNamedPerLink; agent and localapi and CLI tests named in (a) to (c)
- 2026-11-29 mutations on the Mac (each restored, its test failed): M1 serviceLabel never names a service; M2 hand-set services not reported; M3 the every-name cause dropped; M4 domainList shows 5; M5 override-not-held untagged; M6 no dedupe; M7 PointingFailed hides inner causes; M8 Status drops the causes; M9 the agent's pointing failure untagged; M10 Connect's error wraps the problem with %v; M11 causes not sanitized; M12 text status without causes; M13 the refusal sent without its detail; M14 the client drops the detail; M15 resolv.conf's foreign-file cause untagged; M16 its rewrite cause untagged; M17 an unnamed part beside a named one hidden; M18 a prefix sentinel counted as a cause
- 2026-11-29 runs on the Mac (the remote test machine's ssh timed out twice, so nothing ran there): make lint exit 0 (darwin, linux, windows, android vet and lint, 0 issues; the Linux test file compiles and lints); make test exit 2, only lab/labctl's TestGotestSkipAndTimes and TestGotestRunsNodelessPackagesOnTheHost, which fail the same on origin/rewrite 5ac353c8 on a Mac (a temp-path setup failure, not this change); every other package ok
- 2026-11-29 not verified: TestResolvedOtherLinksAreNamedPerLink not run and the Linux mutations (link names dropped, links not grouped) not done; no lab run (DNS lab tests to run: make lab-gotest PKG=./internal/dataplane/dns/... and the agent's DNS tests); (f) and (g) stay open, the ticket stays in in-progress
- 2026-11-29 handoff: code and docs done on tp-292-dns-cause; left: run make lint, make test and lab-gotest PKG=./internal/dataplane/dns/... on Linux, mutate otherLinkDomains (names, grouping), tick (f) and (g), then in-progress → review
- 2026-11-29 review r1 fixes: R1.1 macOS apply() forgets the previous check's hand-set services and other resolvers on an early return (TestAFailedCheckDoesNotNameThePreviousChecksServices, TestAFailedReadOfOtherResolversForgetsThePreviousOnes); R1.2 an Update failure keeps the OS configuration's own Problem beside it (TestAFailedUpdateKeepsTheSystemsOwnCauses); R1.3 a backup write failure is a named cause (TestAFailedBackupIsNamedBesideANamedCause); R1.4 the Connect refusal's causes sanitized in the service (TestTheDNSRefusalsCausesAreSanitized); R1.5 localapi doc.go names the refusal's OS-supplied text and who sees it; R1.6 Linux keeps every domain in the log detail (TestResolvedLogKeepsEveryDomain, Linux, compiled and vetted only); R1.7 each shown domain cut to 64 bytes on a rune boundary (TestDomainListCutsALongList); R1.8 a failed service-name read keeps the last good name (TestAFailedNameReadKeepsTheLastName); R1.9 reference doc: Connect row, names verbatim, domains cut, reverse zones; dns doc.go; R1.10 the scutil fixture's service id was not in any recording; replaced with an obviously made-up one
- 2026-11-29 r1 mutations on the Mac (each restored, its test failed): M19 apply() keeps s.manual/s.others; M20 the backup failure untagged; M21 a failed name read forgets the last name; M22 dnsGuard.problem drops sys.Problem() after an Update failure; M23 the refusal's causes not sanitized; M24 domainList doesn't cut a long domain
- 2026-11-29 r1 runs on the Mac (the remote test machine's ssh timed out twice, 4 min apart): make lint exit 0; make test exit 2, only lab/labctl's TestGotestSkipAndTimes and TestGotestRunsNodelessPackagesOnTheHost (the known Mac temp-path setup failure); dns, agent, localapi and cmd/thinkpol ok; GOOS=linux go vet and go test -c of internal/dataplane/dns ok
- 2026-11-29 handoff (r1): fixes R1.1 to R1.10 done; left for Linux: make lint, make test, make lab-gotest PKG=./internal/dataplane/dns/..., TestResolvedOtherLinksAreNamedPerLink and TestResolvedLogKeepsEveryDomain, the Linux mutations (link names dropped, grouping broken, detail without the full list); then tick (f) and (g) and move in-progress → review
