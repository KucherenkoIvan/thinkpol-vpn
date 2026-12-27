---
id: TP-407
title: "One silent public resolver doesn't stop all names"
milestone: M5
area: dns
stream: core
repo: thinkpol-vpn
size: S
depends_on: []
refs: [docs/design/routing.md#dns]
owner: agent-dns
branch: tp-407-silent-resolver
---

## Goal
An exit node asks its public resolvers in order, two seconds each, and starts with the first one for every name. A device waits two seconds for the exit node. So while the first resolver is silent, a device gets no new name at all, though the second one would answer at once: pages don't open, videos don't start, and the status says all is well, because the link is. On 2026-12-27 two of three lookups of a device failed for some minutes while data kept flowing; this is the likely cause, not a proven one.

## Decisions
- The resolver that answered last is asked first. After one name's wait, the rest go to the one that works; it stays until that one is silent. This holds for a device's direct resolvers too.
- A device waits for an exit node longer than the exit node takes for two resolvers, so the first name gets its answer as well.
- A change of the first resolver is one line in the log, with the resolver's address and no name.
- When most of what a node asked in the last minute got no answer, its health says so. No server is named to be at fault: the device can't know.
- A query is sent once more halfway through its wait: the exit node is asked at one address now, and asking its second one was what covered a lost packet.

## Won't handle
- Asking two resolvers at once: both would see every name.
- Three resolvers of an exit node silent at once: the device gives up after 5 s, so the first name fails. The exit node goes on and puts the silent ones last, so later names are answered.
- More than 32 queries of one device at once: the rest fail at once, as before, and the OS asks again. With two of an exit node's resolvers silent that starts from the 17th, as each is sent twice within the four seconds; once the exit node has put them last, it is over.
- A query to the exit node lost while two of its resolvers are silent: its second copy leaves the exit node too little time, so the name fails and the OS asks again.
- One broken name asked for ten times in a minute, through an exit node and with nothing else asked: the device's health says `dns_no_answer`. The exit node's SERVFAIL doesn't say why.
- Fewer than ten queries in a minute, all without an answer: health says nothing. One name that nobody can answer, asked again and again, would look the same.
- A resolver that is back isn't asked first again until the one in its place is silent.

## Done when
In the lab, an exit node's first resolver goes silent: a device's names go on being answered, the first within its wait and the next at once, and health says nothing. With both silent, health says it within a minute and stops when names are back.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress — owner: agent-dns, branch: tp-407-silent-resolver
- 2026-12-27 in-progress → review — both reviews answered. The lab ran the name tests only; no real device was tried, and nothing OS-specific changed
- 2026-12-27 review → done — merged
