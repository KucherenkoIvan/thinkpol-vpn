---
id: TP-445
title: "A test of suspended links fails now and then"
milestone: M5
area: dataplane
stream: verification
repo: thinkpol-vpn
size: S
depends_on: [TP-436]
refs: []
owner: agent-suspended-links
branch: tp-445-suspended-links-test
---

## Goal
`TestALinkBeingSuspendedTellsOfNoNewNeighbor` fails only when a suspended link is wrong.

## Notes
- It fails in about one of 60 runs on master, over a stream and over datagrams alike: "0 probes; told of 8 links, then of 8". No goodbye reached the phone in those runs.
- The cause isn't known. Either the test expects a goodbye that isn't always sent, or a link is suspended at times without one.

## Done when
The order of events behind it is known and written here, a test forces it, and 500 runs pass.

## Log
- 2026-12-29 created in backlog, seen while TP-444 was checked
- 2026-12-29 backlog → in-progress — owner: agent-suspended-links, branch: tp-445-suspended-links-test
