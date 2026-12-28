---
id: TP-424
title: "A phone routes by a site's name"
milestone: M5
area: mobile
stream: clients
repo: thinkpol-vpn
size: L
depends_on: [TP-423]
refs: [R2, R4, docs/design/routing.md#routing-rules-and-dns]
owner: "agent-names"
branch: "tp-424-names"
---

## Goal
A rule by name, such as `domain-suffix:example.ru -> direct`, works on a phone, from the space's rules and from the member's own list. A country's list of addresses misses sites that are hosted elsewhere, and takes in foreign ones.

## Decisions
- Owner, 2026-12-28: after TP-423 and on top of it, on phones first. Computers keep to address ranges until they route in the app as well.
- One address may serve several sites. A connection that a rule sends into the tunnel must not go direct because another site at the same address does.

## Won't handle
- An app that looks names up by a service of its own, encrypted: the rules by address are all that counts for it, as far as the connection itself doesn't name the site.
- ICMP errors and packets in fragments of a connection to a site that goes into the tunnel: both are dropped. A large UDP datagram to such a site gets no answer, and an app learns of a smaller path only from TCP, which the tunnel already keeps to its own size. TCP, and UDP in whole packets as DNS and QUIC send it, aren't affected.
- Two sites at one real address and port, both in the tunnel, reached from one port of the phone at once: the second connection is refused (a TCP reset; UDP is dropped), and the app tries again from another port. A first one that has been idle for over 2 minutes, or that an app opened to the real address itself, gives way instead: it ends in a reset at its next packet, and until then its answers go to the second, where TCP refuses them.
- A site's other real addresses: a connection goes to the first of each family. If that one is dead, the site fails as an address does, until its answer changes: refused where the address refuses, and otherwise after the wait of the phone's own TCP.
- An app that keeps a site's real address from before the rule: the rules by address count for it until it asks again. Android itself keeps none of the resolver's answers.
- A list of names (`geosite`) decides how a name is looked up, not which way its connections go, as before.
- A connection in the tunnel whose site turns direct ends at its next packet, not at once.
- The member's own list by name on a computer: refused with "only a phone routes by a site's name".

## Done when
In the emulator: a site named by a rule sees the phone's own address though no list has its address, one off the rules sees the exit's, and of two sites at one address each goes its own way.

## Notes
- One page on how a connection gets its name comes before the code, and what a wrong guess does.

## Log
- 2026-12-28 created in backlog
- 2026-12-28 backlog → in-progress — owner: agent-names, branch: tp-424-names. The resolver answers a name that a rule by name decides with an address of the phone's own, and the way is chosen as the connection opens
- 2026-12-28 seen in the emulator (Android 16), in a test space:
  - "a site direct, the rest by an exit": the named site sees the phone, another name at the same address sees the exit; TCP, UDP, ping, and an address of the other family alike. A new connection takes 0.38 ms (0.40 ms to an address that goes direct), and the rate is the same.
  - "a site in the tunnel, the rest direct": the named site sees the exit, all else the phone. The range of the site addresses stays with the VPN.
  - A changed rule counts from the next packet. A connection held while its site was direct was reset as the site went into the tunnel.
  - `test/leaks.sh` of `thinkpol-android` has a check for this, `site`: 0 packets in the clear as all addresses turn direct for a second, as the core is killed, and as the rule goes while an app keeps the site's address.
- 2026-12-28 Android's own DNS cache outlives a new VPN: it gave out a site's real address after a rule for it had come. All the resolver's answers on a phone now say that they don't keep (TTL 0), and Android asks for each connection.
- 2026-12-28 `thinkpol-android`, branch `tp-424-names`: the page "Addresses and sites" takes a site beside the addresses
- 2026-12-28 review by go-paranoid and Grok, one leak found by both: an answer with a public address beside a local one left the public one as it was, and the address rules decided. Now a site address stands for it. Also fixed: a lookup under way as a rule by name comes is answered by the new rules; an old entry no longer takes a port's new connection into the tunnel; an IPv6 datagram's checksum never says "none". Cut: a site's further real addresses, and forgetting all sites when the last rule by name goes
- 2026-12-28 the emulator again with the review's fixes: the same results, and `test/leaks.sh site` 0 in the clear three times
- 2026-12-28 `TestTheNumberOfDirectConnections` failed once for another branch: an answer counts as use, and under load the first socket's was taken in after the second one's. The test's far end is silent now
- 2026-12-28 full lab and race runs on ca830f87 pass, but for a race in `TestDiagWithoutAnAgentExitsBySysexits` between its own cleanup and gRPC's logger, in files this branch doesn't touch. Not verified: a real phone, and Android before 16
- 2026-12-28 in-progress → review
- 2026-12-28 review → done: diff read, full lab on ca830f87 green; after it only a test and this ticket changed
