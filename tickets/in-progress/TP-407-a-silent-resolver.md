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
An exit asks its public resolvers in order, two seconds each, and starts with the first one for every name. A device waits two seconds for the exit. So while the first resolver is silent, a device gets no new name at all, though the second one would answer at once: pages don't open, videos don't start, and the status says all is well, because the link is. On 2026-12-27 two of three lookups of a device failed for some minutes while data kept flowing; this is the likely cause, not a proven one.

## Decisions
- The resolver that answered last is asked first. After one name's wait, the rest go to the one that works; it stays until that one is silent. This holds for a device's direct resolvers too.
- A device waits for an exit longer than the exit takes for two resolvers, so the first name gets its answer as well.
- A change of the first resolver is one line in the log, with the resolver's address and no name.
- When most of what a node asked in the last minute got no answer, its health says so. No server is named to be at fault: the device can't know.

## Won't handle
- Asking two resolvers at once: both would see every name.
- Three resolvers of an exit silent at once: the device gives up after 5 s, so the first name fails. The exit goes on and puts the silent ones last, so later names are answered.
- More than 32 questions of one device at once: the rest fail at once, as before, and the OS asks again. While the first resolver is silent they wait two seconds each, once.
- Fewer than ten questions in a minute, all without an answer: health says nothing. One name that nobody can answer, asked again and again, would look the same.
- A resolver that is back isn't asked first again until the one in its place is silent.

## Done when
In the lab, an exit's first resolver goes silent: a device's names go on being answered, the first within its wait and the next at once, and health says nothing. With both silent, health says it within a minute and stops when names are back.

## Log
- 2026-12-27 created in backlog
- 2026-12-27 backlog → in-progress — owner: agent-dns, branch: tp-407-silent-resolver
