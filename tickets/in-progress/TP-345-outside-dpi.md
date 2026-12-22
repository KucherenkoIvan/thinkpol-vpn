---
id: TP-345
title: "The lab judges the disguise with tools we didn't write"
milestone: M3
area: lab
stream: verification
repo: thinkpol-vpn
size: L
depends_on: []
refs: [docs/design/lab.md#censor-lab]
owner: agent-verification
branch: tp-345-outside-dpi
---

## Goal
Outside traffic-inspection tools (nDPI and OpenGFW are the candidates) and a recorded real browser say whether our traffic stands out, in place of the censor we wrote ourselves.

## Decisions
- The home-made censor goes. Only the check that a stranger probing a server sees a normal website stays (owner, 2026-12-22).
- A real censored network is tried by hand before a release, with the owner's yes each time.

## Won't handle
- Censors nobody has built a public tool for.

## Done when
One command shows, for each transport, what each outside tool calls it, and how its sizes and timing compare with the browser's. The old censor modules are gone from the tree.

## Notes
- Neither tool has been tried here yet: start by checking that they run in the lab and catch plain WireGuard.
- The stranger check includes connections that a `reality` server hands to a worker: they may tolerate a different number of ChangeCipherSpec records than the main listener.
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-032-censor-whitelist-ja3-throttle.md`, `git show 6005a763:tickets/backlog/TP-343-rhythm-exchange-freshness-chains.md`, `git show 6005a763:tickets/backlog/TP-257-reality-handoff-ccs-tolerance.md`. Where they differ, this ticket wins.

## Log
- 2026-12-22 created in backlog; absorbs TP-032, TP-343, TP-257
- 2026-12-22 backlog → in-progress — owner: agent-verification, branch: tp-345-outside-dpi
