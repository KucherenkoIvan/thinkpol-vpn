---
id: TP-347
title: "Comments say only what the code can't"
milestone: M3
area: all
stream: verification
repo: thinkpol-vpn
size: L
depends_on: []
refs: []
owner: agent-tp-347
branch: tp-347-comments
---

## Goal
About a quarter of the product code's lines are comments, and many repeat the code. After one sweep, a comment is there only when a person couldn't work it out from the code in front of them (owner, 2026-12-22).

## Decisions
- Product Go code only: not tests, not the lab, not `doc.go` files (product docs get their own revision later).
- No code changes at all. A check compares the code before and after with comments left out.
- Worked by several agents at once, one group of packages each.

## Won't handle
- Code that needs a comment because it is hard to follow: the feature that touches it next simplifies it.

## Done when
The comments that restate code are gone, the ones that give a reason, a limit or an outside fact are still there and short, and the check shows the code is the same.

## Notes
- Nothing yet.

## Log
- 2026-12-22 created in backlog
- 2026-12-22 backlog → in-progress — owner: agent-tp-347, branch: tp-347-comments (six groups of packages, one agent each, merged into it)
- 2026-12-22 reviewed in four parts by go-paranoid and Grok: 33 comments restored or corrected (lock rules, contracts, security reasons; two said something the code doesn't do). No code changed: 303 files compared with comments left out. `make lint` passes at 004828bf; `make test` passes except TestAReattachedFarEndIsAckedAfresh, which fails as often on master (87 of 1,200 cases under the race detector); TP-322 takes it
- 2026-12-22 in-progress → done — merged into master
