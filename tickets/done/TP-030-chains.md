---
id: TP-030
title: "Chains: traffic leaves through several hops, with several exits at once"
milestone: M3
area: dataplane
stream: core
repo: thinkpol-vpn
size: M
depends_on: [TP-015, TP-023]
refs: [R5, N9, docs/design/overlay.md#data-plane-every-node-one-binary]
owner: agent-tp-030
branch: tp-030-chains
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
- A `geoip:` rule whose list the device doesn't have, its chain missing or not. Its addresses aren't known, so they take the next rule that isn't direct: another chain's exit, never directly. Status names the rule and the chain (RR94).
- A name rule's traffic: only its names' DNS follows the chain, the flow follows the address rules, as before (RR29). Status says so for each such rule.
- An exit that is also a relay or entry on a path the device keeps: the device sees it as that.
- Large non-TCP packets toward a device whose own link is the narrowest are lost (RR72).

## Done when
In the lab, on a bad network: one rule leaves through `ru → nl` while another goes straight to `de`. A capture on the middle relay shows only ciphertext. A rule naming a chain the device doesn't have blocks its traffic, and status says so.

## Notes
- Most of this exists: chains and hop lists in the map, `chain:<name>` rules, one WireGuard device per exit, the check that two chains end at different exits, and a lab test with one relay (`TestEgressThroughAnExit`).
- What was missing: a device getting only its own chains (every device got all of them), and proof that two chains with different exits, one of them with two relays, work at the same time.
- The older, longer notes: `git show 6005a763:tickets/backlog/TP-030-chains.md`, `git show 6005a763:tickets/backlog/TP-317-need-to-know-exits.md`. Where they differ, this ticket wins.

## Log
- 2026-10-10 created in backlog
- 2026-10-10 docs (TP-003 review): chains in use at once end at different exits; acceptance uses `de` for the second exit; destination routing
- 2026-10-10 docs (TP-006 review): notes from the path layer
- 2026-10-12 docs (TP-013 review): notes from the ingress and egress settings
- 2026-10-12 docs (TP-014 review): notes from egress on Linux
- 2026-10-15 docs (backlog grooming): split note
- 2026-12-22 rewritten as one feature; absorbs TP-317
- 2026-12-22 size L → M and dependencies on TP-199 and TP-322 dropped: the code already does most of it
- 2026-12-22 backlog → in-progress — owner: agent-tp-030, branch: tp-030-chains
- 2026-12-23 in-progress → review — a device's section holds only its chains, both ends of a path keep to the MTU of the servers' links between them, status names a rule whose chain is missing (`rule_chain_unavailable`). On 24b49c7e: `make lint` and `make test` 0; TestChains and the lab tests of DNS, egress, health, MTU and the local API passed; the packages' tests in lab nodes passed but for one timing bound in `dns` under load, which passed alone. The full `make lab-test` ran before the review fixes: its failures were TestLocalAPI (its expectation fixed here), TestAShadowLinkIsRetired (passed alone) and TestNotSentLowatKeepsThroughput (known, TP-346). Review: Grok and go-paranoid, answered.
- 2026-12-23 review → done — merged into master
