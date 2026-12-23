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

## Won't handle
- **The site's own ending varies.** nginx refuses a replay and closes: with a FIN if it had read everything sent, with a bare reset if some was still unread. Which one is a matter of microseconds (15 to 92% resets, by load). The server passes on whichever it got, but may get it in other proportions than a direct connection, because it forwards the segments one by one (39% resets against 22% in one set of runs, 40% against 43% in another).
- **A stopped reader with megabytes unread.** The server's buffers hold a part of the answer, so the site finishes and closes earlier than it would directly: with 3 MB unread, the second write after that draws a reset, where the site alone draws none yet.
- **A bare reset of the site's can still arrive as a FIN, then a reset,** when the other direction reads in the microsecond between the failed write and its note of the reset, or when the site resets before a worker refuses a hello its router let through. The site ends replays both ways, so one of these tells nothing.

## Done when
Against a real nginx on Linux, the replay and the reader that stopped both end at the server as at the site, in 200 runs in a row. `TestAStrangerGetsTheSitesAnswer` takes either ending for the replay.

## Notes
- The failures of `TestAStrangerGetsTheSitesAnswer` that started this ticket aren't the race in Decisions. Captured on both sides of the server, every ending a prober saw was the one the site had sent: 450 of 450 replays before the fix, 600 of 600 after. The test compares two connections, and the site ends the two differently: that part of the test, run 60 times alone, failed 17 times. So for the replay it now takes a close and a reset as the same ending; the order is checked by the package's own tests.
- The race is real, though: with the order forced on Linux sockets, 143 of 200 clients lost the site's answer and its FIN. A write that fails on the site's reset also takes the reset from the socket, so a bare reset then read as a FIN; that is fixed too.
- What the site's kernel does (nginx, Linux). The prober reads everything: the answer, the FIN, then a reset for what it sends after. The prober stopped reading: a reset at its next write, the unsent rest dropped. The server did the same in 200 runs of each of four such probes.

## Log
- 2026-12-23 created in backlog, from a full lab run of TP-346
- 2026-12-23 backlog → in-progress — owner: agent-tp-353, branch: tp-353-replay-reset-order
- 2026-12-23 in-progress → review — both reviews answered. `TestAStrangerGetsTheSitesAnswer` still fails at times on the replay, for the reason in Notes. Not verified: any site but the lab's nginx
- 2026-12-23 review → done — merged; the lab test takes either of the site's endings for a replay
