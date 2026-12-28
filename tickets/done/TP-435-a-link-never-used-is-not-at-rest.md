---
id: TP-435
title: "A link that never connected doesn't read \"at rest\""
milestone: M5
area: agent, desktop app, phone app, admin app
stream: clients
repo: thinkpol-vpn
size: S
depends_on: [TP-433]
refs: [docs/design/path-liveness.md#idle-and-double-failure, docs/design/desktop-client.md#the-desktop-app]
owner: agent-link-states
branch: tp-435-link-states
---

## Goal
The window says "at rest", with the green dot, only of a link that was up and has gone quiet. Today it says so of a direct link nobody has used yet, though nobody knows whether it can be had, and of a link at rest while it is being dialed again.

## Decisions
- Reported by the owner on 2026-12-29: a link that hasn't started yet reads as suspended before it gets to connect.
- **The core keeps the state** (Owner, 2026-12-29). The links and their dial loops report each change, and the core keeps one state per neighbor: up, connecting, never used, at rest, down. Health, `Reach`, telemetry and the local API read that one; the local API has it as one enum in place of `up` and `suspended`. Both apps and `tpol status` only put it into words, the same ones, and work nothing out themselves.
- **The documented life of a link says so too** (Owner, 2026-12-29: "Suspend logic also changed the documented transport lifecycle."). Written once, in `internal/dataplane/path/doc.go`, "The state of a neighbor"; the transport contract, the plugin contract and the guide for authors agree with it.
- When links are dialed doesn't change: a direct link still waits for its first traffic (`internal/dataplane/path/doc.go`, "Suspended links").
- Neither a link never used nor one being dialed for the first time is a problem to health, as today. Health and `Reach` count both as they count one at rest, so that a link that wakes is no news. A server's record leaves both out: it has no words for them.
- The admin app reads the state too: of its own computer's links only one that is down is wrong. One never used or being dialed is left out of that computer's word, as out of a server's record, so the page has the other end's word for it, or "unknown".
- In both apps: "connecting…" for one being dialed and "not used yet" for one never used, both with a grey dot.

## Done when
In a test on the fake clock, a direct link reads as never used after the start, as being dialed from its first packet on, then up, then at rest, then as being dialed again; one whose first dial fails reads as failed. Both apps and `tpol status` show each of these. The transport contract, the plugin contract and the guide say when a link is closed and dialed again.

## Won't handle
- A first dial that nobody answers reads as connecting until its time is over, which for a transport that is slow to dial is longer than the 6 s after which it read as down before.
- A link that waits for its `link_redial_interval_ms` with a packet for it reads as what it was before: nothing is dialed yet.
- With one entry node down and the other one's very first dial under way, health says "a neighbor is down" until that dial fails too, and only then "no link is up".

- Of transports picked in an order, a first one that fails reads as "no answer" until the next one answers, about a second later. Waiting for all of them would hold back a real problem too.
- A link that closes reads as up until its transport has closed it, at most about a second later.
- An app newer than the service it talks to says "no answer" of every link until the service is updated too: they are built together.

## Log
- 2026-12-29 created in backlog
- 2026-12-29 backlog → in-progress — owner: agent-link-states, branch: tp-435-link-states
- 2026-12-29 in-progress → review — the core keeps the state, the docs of a link's life agree; one review, its findings answered; apps on their own branches `tp-435-link-states`
- 2026-12-29 review → done — merged; the full lab passes on the branch's last commit in its second run, the first had two failures that aren't this ticket's (TP-436's lost goodbye, TP-437)
