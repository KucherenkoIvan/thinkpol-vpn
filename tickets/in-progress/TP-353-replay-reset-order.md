---
id: TP-353
title: "A replayed connection ends exactly as at the site"
milestone: M3
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: S
depends_on: [TP-346]
refs: [C6, docs/design/transports.md#transports]
owner: agent-tp-353
branch: tp-353-replay-reset-order
---

## Goal
Someone who replays a member's connection to a `reality` server sees it end the way the site ends it, every time.

## Decisions
- What the site does with a replay: it answers the hello, refuses what follows, closes (FIN), and resets when more data arrives. The server sometimes sends the reset without the close before it.
- The cause: in `splice.go`, two directions run at once. When the write to the site fails, `splice` resets the client right away, though `toClient` may not have passed on the site's last bytes and its FIN yet.
- `toClient` already passes on the FIN and then the site's reset. So the reset belongs to it, and the writing direction should leave the order alone.
- **Someone who stops reading** must not get their reset late because of this: the site resets them at once, whatever is still unread. Waiting for `toClient` without that case swaps one difference for another.

## Done when
Against a real nginx on Linux, the replay and the reader that stopped both end at the server as at the site, in 200 runs in a row. `TestAStrangerGetsTheSitesAnswer` stays as it is.

## Log
- 2026-12-23 created in backlog, from a full lab run of TP-346
- 2026-12-23 backlog → in-progress — owner: agent-tp-353, branch: tp-353-replay-reset-order
