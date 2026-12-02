---
id: TP-306
title: "The unsent bound shrinks back after a queue drains"
milestone: M3
area: dataplane/transport
stream: transports
repo: thinkpol-vpn
size: S
depends_on: [TP-305]
refs: [docs/design/transports.md#transports, docs/design/overlay.md#data-plane-every-node-one-binary]
owner: ""
branch: ""
---

## Goal
After a queue drains, a reality link's unsent bound comes back down close to the path's rate × round trip, so a drained link doesn't keep extra delay in the kernel.

## Context
- Reality keeps the current bound while the new estimate is within 2/3–3/2 of it (internal/dataplane/transport/reality/notsent.go).
- After a queue drains, the bound can rest at up to 0.6 × rate × base RTT one way and 1.5 × two way. Its own wait keeps the measured minimum round trip high enough to hold it there.
- That is up to 1.5 round trips of added delay each way. It is still less than before TP-305, which had no bound.
- A reviewer proposed an asymmetric step and judged it safe together with the rate's skip of intervals where the bound changed.

## Scope
- An asymmetric step: shrink on any drop below about 0.8 of the current bound; grow only past 3/2. That narrows the band to about 0.45 (one way) and 0.83 (two way) of rate × RTT.
- Shrinking to the estimate on any drop would close the band, at the cost of a setsockopt per tick of jitter; pick between the two from the model tests and write down why.

## Out of scope
- Outer congestion control.
- The bound's floor and ceiling.

## Acceptance
- [ ] the path model tests (internal/dataplane/path/pace_sim_test.go) show the narrower band after a drain, one way and two way
- [ ] no runaway growth and no collapse to the floor in those tests
- [ ] the lab guard (TestNotSentLowatKeepsThroughput) still passes
- [ ] the docs' band numbers are updated (reality's notsent.go, path's doc.go, configuration.md, overlay.md)
- [ ] every new test is mutation-checked, the mutations listed in the Log
- [ ] `make lint` and `make test` pass

## Notes

## Log
- 2026-12-02 created in backlog (from TP-305's review)
