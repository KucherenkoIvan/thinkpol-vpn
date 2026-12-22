---
id: TP-340
title: "A Mac stays responsive while it uploads"
milestone: M3
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: M
depends_on: []
refs: [docs/design/transports.md#transports, RR65]
needs_human: macos
owner: agent-tp-340
branch: tp-340-mac-upload-lag
---

## Goal
On a slow uplink, uploading through the tunnel from a Mac no longer adds hundreds of milliseconds to everything else.

## Decisions
- A writer on macOS holds data back itself, up to the bound Linux already uses (design approved by the owner, 2026-12-13).

## Won't handle
- Nothing yet.

## Done when
On the owner's Mac on a slow uplink: tunnel ping during an upload at least as good as the experiment's (140–300 ms median, from 400–1130 ms), upload within 10 % of today's.

## Notes
- Branch `tp-340-darwin-unsent-cap` has the design.
- In the same file: after a queue drains, the bound may rest too high, adding up to 1.5 round trips of delay.
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-340-darwin-adaptive-unsent-cap.md`, `git show 6005a763:tickets/backlog/TP-306-unsent-bound-shrinks-after-drain.md`. Where they differ, this ticket wins.

## Log
- 2026-12-13 created in backlog (owner, 2026-12-13)
- 2026-12-22 rewritten as one feature; absorbs TP-306
- 2026-12-23 backlog → in-progress — owner: agent-tp-340, branch: tp-340-mac-upload-lag
