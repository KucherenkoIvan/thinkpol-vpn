---
id: TP-185
title: "Access grants: chains per member, device reachability"
milestone: M4
area: features
stream: administration
repo: thinkpol-vpn
size: M
depends_on: []
refs: [A3]
owner: ""
branch: ""
---

## Goal
An admin decides which chains a member may use, and whether a device is reachable by the whole space or only by its owner (PRD A3).

## Notes
Built with other tickets, in the space's spec and the admin app; the controller this ticket was written for became that app.
- The exits and chains a device may use: `TestADeviceGetsOnlyItsChains`, `TestTheExitsADeviceOffers`.
- Who reaches whom: the spec's paths, drawn as lines on the canvas. A device has a way only to those it has a line with.

## Log
- 2026-11-07 created in backlog (MVP triage against PRD A3)
- 2026-12-29 backlog → done — checked against thinkpol-admin c00ec5b: nothing of the goal is missing
