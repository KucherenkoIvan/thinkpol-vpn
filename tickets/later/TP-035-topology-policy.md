---
id: TP-035
title: "The admin sets rules for one device"
milestone: M4
area: features
stream: administration
repo: thinkpol-vpn
size: M
depends_on: []
refs: [R3]
owner: ""
branch: ""
---

## Goal
An admin gives one device rules of its own, beside those that the space has for every device.

## Notes
- The rest of this ticket is built: chains, hop groups and the space's rules live in the spec, and `tpol-admin` refuses wrong ones.
- Until then: a member makes rules for their own device, which go ahead of the space's, and the admin picks each device's exits.

## Done when
A rule set for one device is in that device's part of the map and in no other's, and the member's own rules still go ahead of it.

## Log
- 2026-10-10 created in backlog
- 2026-10-12 docs (TP-013 review): notes from the ingress and egress settings
- 2026-10-15 docs (backlog grooming): acceptance for hop groups and rule-set policy
- 2026-10-15 docs (backlog grooming, review fixes): hop-group acceptance cites DESIGN/PRD R6
- 2026-11-07 TP-139 verdicts noted
- 2026-11-07 docs (MVP triage, PRD R3): acceptance for a per-device custom rule
- 2026-12-27 the defaults of a space are decided and have tickets of their own
- 2026-12-29 backlog → later — cut to what isn't built; after the MVP (owner)
