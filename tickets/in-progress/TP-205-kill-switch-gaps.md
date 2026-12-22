---
id: TP-205
title: "The kill switch closes its two known gaps"
milestone: M3
area: dataplane/firewall
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-048]
refs: []
needs_human: macos
owner: agent-tp-205
branch: tp-205-kill-switch-gaps
---

## Goal
On macOS, the kill switch comes back by itself after another program flushes the firewall. On Linux, it reacts at once when a bridge becomes the uplink, not after up to 15 seconds.

## Decisions
- These are leaks, so they are handled fully.

## Won't handle
- Nothing yet.

## Done when
macOS: after `pfctl -F all` the kill switch is enforced again without a reboot. Linux, in the lab: no packet leaves outside the tunnel when the uplink becomes a bridge.

## Notes
- macOS part: first find out whether the hook can be added back without discarding what the other program loaded. If it can't, bring the options to the owner.
- The IPv6 guard hangs on the same hook. Its reading of pf's skip list should also fail closed, as the kill switch's does (from TP-295).
- RR58 and RR61 describe the gaps.
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-205-macos-restore-apple-pf-hook.md`, `git show 6005a763:tickets/backlog/TP-209-kill-switch-watches-links-and-routes.md`. Where they differ, this ticket wins.

## Log
- 2026-11-12 created in backlog (from TP-048's review)
- 2026-12-22 rewritten as one feature; absorbs TP-209
- 2026-12-22 backlog → in-progress — owner: agent-tp-205, branch: tp-205-kill-switch-gaps
