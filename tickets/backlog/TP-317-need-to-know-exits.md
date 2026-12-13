---
id: TP-317
title: "Need-to-know exits: a device gets only its chains"
milestone: M3
area: agent
stream: core
repo: thinkpol-vpn
size: M
depends_on: []
refs: [docs/design/config-revision.md#the-space-directory-nodekey-spacepub-mapbin]
owner: ""
branch: ""
---

## Goal
A device's section carries only the chains its rules and presets use, plus those the admin allows it, and no paths, peers or routes to any other exit, so a seized device holds no other exit's keys or addresses.

## Scope
1. The builder's chains per device and spec `nodes[].chains`, as in the note's "Need-to-know exits (D3)" (docs/design/config-revision.md#the-space-directory-nodekey-spacepub-mapbin).
2. Paths to the exits of every other chain dropped, with their peers and the routes along them.
3. No plan failure for a chain the device doesn't receive; a missing path to a chain it does receive still fails the plan.
4. A member's own rule naming a chain the section lacks blocks what it matches (rules `ReasonNoChain`), and status reports it skipped.

## Out of scope
- Map field changes: TP-316.

## Acceptance
- [ ] a device in a space with two chains, whose rules use one, gets that chain only, and no peer or path to the other chain's exit; tested
- [ ] spec `nodes[].chains` adds a chain to one device only; tested
- [ ] a member's rule naming an absent chain blocks its traffic and is reported skipped, never sent direct; tested
- [ ] `go test ./...`, `make lint` and `GOOS=linux go vet ./...` pass on the Mac; `make test` and `make lab-test` pass on the remote Linux machine (or on the Mac while the remote can't run the full lab)

## Notes
- 2026-12-11: D3 (owner): a device gets only its chains, and no paths or peers to other exits.

## Log
- 2026-12-11 created in backlog (configuration revision r6, approved by the owner 2026-12-11)
