---
id: TP-042
title: "The admin app opens a real space, edits it and publishes"
milestone: M4
area: control-plane
stream: administration
repo: thinkpol-admin
size: L
depends_on: [TP-043, TP-361]
refs: [A1, A5, A6, A7, docs/design/control-plane.md#control-plane-the-controller-on-go-kernel]
owner: agent-admin
branch: tp-042-real-space
---

## Goal
"Edit, press Publish, done" (owner). The app opens the folder a space lives in, shows it, and Publish builds the next map and hands it to the thinkpol on the same machine, from where it spreads by itself.

## Decisions
- (owner, 2026-12-24) thinkpol's API is the contract: the app gives the map to the installed thinkpol through the local API. That call checks it like a map from another machine, and it can be tried by hand.
- Opening a space reads its spec, keys and the map in use; nothing is written before Publish.
- Before Publish the app shows what changes, which links reconnect, and who would be cut off. A map that cuts a machine off is refused, as the builder does.
- After it, each machine shows which map it runs. One that is off takes it when it returns.
- Every published map is kept, and an earlier one can be brought back as unpublished changes.
- One app per folder: a second one says so and stops.

## Won't handle
- Creating a new space or adding a server: their own designs come first.
- What the servers see of each other: the app shows only what the thinkpol on its machine knows.
- Signing in from another device: TP-186.

## Done when
In the lab: a space of two servers and three devices is opened, a chain is changed on the canvas, Publish is pressed, and every machine runs the new map.

## Notes
- Whatever shows a country list also shows its source and the attribution its licence asks for (`lists.Format.Attribution`).

## Log
- 2026-10-10 created in backlog
- 2026-10-10 notes from TP-016 review: list provenance and attribution in the panel
- 2026-10-13 docs (TP-062): do not start before the panel's authn/authz design exists (blocking note)
- 2026-10-15 backlog → blocked — panel authn/authz design missing (backlog grooming)
- 2026-10-15 docs (backlog grooming, review fixes): Blocked by names who can unblock
- 2026-10-15 docs: depends on TP-086 (frontend stack revisit)
- 2026-11-07 docs: the panel design is TP-186; depends on it
- 2026-12-24 blocked → backlog — rewritten as one feature: the panel is the admin app, and it answers only on the machine it runs on, so it no longer waits for TP-186
- 2026-12-25 backlog → in-progress — owner: agent-admin, branch: tp-042-real-space
