---
id: TP-030
title: "Chains: traffic leaves through several hops, with several exits at once"
milestone: M3
area: dataplane
stream: core
repo: thinkpol-vpn
size: L
depends_on: [TP-015, TP-023, TP-199, TP-322]
refs: [R5, N9, docs/design/overlay.md#data-plane-every-node-one-binary]
owner: ""
branch: ""
---

## Goal
A rule can send traffic through a chain of nodes (entry, relays, exit), and different rules can use different chains at the same time.

## Decisions
- A device gets only the chains its rules use or its admin allows, so a seized device knows no other exit (owner, 2026-12-11).
- First hop must allow ingress, last must allow egress (N9). Two chains in use may not end at the same exit.
- When a chain's exit dies, its traffic stops until the exit is back. It never goes out another way. Picked on the owner's behalf, 2026-12-22.

## Won't handle
- Backup exits. Traffic of that chain stops; the member can pick another chain.
- Backup entries and relays: TP-031.

## Done when
In the lab, on a bad network: one rule leaves through `ru → nl` while another goes straight to `de`. A capture on the middle relay shows only ciphertext. A rule naming a chain the device doesn't have blocks its traffic, and status says so.

## Notes
- Multi-relay forwarding already works in the path layer (`netmap.Section.Routes`); what is missing is chains in the map, the router's `chain:<name>` action and one WireGuard device per exit.
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-030-chains.md`, `git show 6005a763:tickets/backlog/TP-317-need-to-know-exits.md`. Where they differ, this ticket wins.

## Log
- 2026-10-10 created in backlog
- 2026-10-10 docs (TP-003 review): chains in use at once end at different exits; acceptance uses `de` for the second exit; destination routing
- 2026-10-10 docs (TP-006 review): notes from the path layer
- 2026-10-12 docs (TP-013 review): notes from the ingress and egress settings
- 2026-10-12 docs (TP-014 review): notes from egress on Linux
- 2026-10-15 docs (backlog grooming): split note
- 2026-12-22 rewritten as one feature; absorbs TP-317
